#!/bin/sh
# Install a fresh systemd service from an extracted Linux release.
set -eu
umask 077
export LC_ALL=C
cd "$(dirname "$0")"
# With --token-stdin the server has already created the token.
token_stdin=false
if [ "${1:-}" = --token-stdin ]; then
    token_stdin=true
    shift
fi
if [ "$(id -u)" != 0 ] || [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
    echo "Usage: sudo ./install-linux.sh [--token-stdin] watcher.example.com[:port] [/absolute/path/to/cloudflare.token]" >&2
    exit 2
fi

valid_endpoint() {
    case "$1" in
        ''|*[!a-zA-Z0-9.:-]*) return 1 ;;
    esac
    printf '%s\n' "$1" | awk '
        {
            fields = split($0, endpoint, ":")
            if (fields > 2) exit 1
            if (fields == 2 && (endpoint[2] !~ /^[0-9]+$/ || endpoint[2] < 1 || endpoint[2] > 65535)) exit 1
            host = endpoint[1]
            sub(/[.]$/, "", host)
            if (length(host) < 1 || length(host) > 253) exit 1
            labels = split(host, label, /[.]/)
            ipv4 = host ~ /^[0-9.]+$/
            if (ipv4 && labels != 4) exit 1
            for (i = 1; i <= labels; i++) {
                if (ipv4 && (label[i] > 255 || label[i] ~ /^0[0-9]/)) exit 1
                if (length(label[i]) > 63 || label[i] !~ /^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?$/) exit 1
            }
        }
    '
}
if ! valid_endpoint "$1"; then
    echo 'Expected a server hostname with an optional port from 1 to 65535.' >&2
    exit 2
fi
supplied=
if "$token_stdin"; then
    IFS= read -r supplied || true
    # A token file saved on Windows ends its line with a carriage return.
    supplied=${supplied%"$(printf '\r')"}
    case "$supplied" in
        *[!0-9a-fA-F]*) supplied= ;;
    esac
    if [ "${#supplied}" -ne 64 ]; then
        echo 'Expected the 64-character token on standard input.' >&2
        exit 2
    fi
fi
[ -d /run/systemd/system ] && [ "$(systemctl --version | awk 'NR == 1 {print $2}')" -ge 247 ] || {
    echo 'Requires a running systemd version 247 or newer.' >&2
    exit 1
}

binary=/usr/local/bin/vmwatcher
service=vmwatcher.service
unit=/etc/systemd/system/$service
wants_dir=/etc/systemd/system/multi-user.target.wants
enable_link=$wants_dir/$service
config_dir=/etc/vmwatcher
state_dir=/var/lib/vmwatcher
private_state_dir=/var/lib/private/vmwatcher
runtime_dir=/run/vmwatcher
private_runtime_dir=/run/private/vmwatcher
token=$config_dir/agent.token
access_token=$config_dir/cloudflare.token

exists() {
    [ -e "$1" ] || [ -L "$1" ]
}

for path in "$binary" "$unit" "$unit.d" "/run/systemd/system/$service.d" \
    "/usr/local/lib/systemd/system/$service.d" "/usr/lib/systemd/system/$service.d" "/lib/systemd/system/$service.d" "$enable_link" \
    "$config_dir" "$state_dir" "$private_state_dir" "$runtime_dir" "$private_runtime_dir"; do
    if exists "$path"; then
        echo "Existing installation or file at $path. No changes made." >&2
        exit 1
    fi
done
if [ -L "$wants_dir" ]; then
    echo "Unexpected symlink at $wants_dir. No changes made." >&2
    exit 1
fi
# The service gets every group this account belongs to.
only_own_group() {
    [ "$(id -gn vmwatcher)" = vmwatcher ] && [ "$(id -Gn vmwatcher)" = vmwatcher ]
}
# Only reuse an account that cannot log in, such as one left by an earlier install.
if account=$(getent passwd vmwatcher); then
    if ! printf '%s\n' "$account" | awk -F: '$3 < 1 || $3 >= 1000 || $7 !~ /\/(nologin|false)$/ { exit 1 }'; then
        echo 'An unrelated vmwatcher account exists. No changes made.' >&2
        exit 1
    fi
    if ! only_own_group; then
        echo 'The existing vmwatcher account belongs to other groups. No changes made.' >&2
        exit 1
    fi
fi
existing_group_id=$(getent group vmwatcher | cut -d: -f3)
if [ "$(systemctl show --property=LoadState --value "$service")" != not-found ]; then
    echo "Unable to confirm that $service is unused. No changes made." >&2
    exit 1
fi
# Catch a wrong architecture or incomplete archive before creating permanent files.
./vmwatcher --help >/dev/null

invalid_access_file() {
    echo 'Expected a root-owned mode-0600 Cloudflare credential file at an absolute path, with two nonempty lines containing the client ID and secret.' >&2
    exit 2
}

access_source=
if [ "$#" = 2 ]; then
    case "$2" in
        /*) ;;
        *) invalid_access_file ;;
    esac
    [ -f "$2" ] && [ ! -L "$2" ] || invalid_access_file
    # Pin the opened file so a changed source path cannot redirect the later copy.
    exec 3< "$2"
    access_source=/proc/self/fd/3
    access_info=$(stat -Lc '%F:%u:%a:%s' "$access_source") || invalid_access_file
    case "$access_info" in
        'regular file:0:600:'*) ;;
        *) invalid_access_file ;;
    esac
    access_size=${access_info##*:}
    [ "$access_size" -le 4096 ] || invalid_access_file
    awk -v size="$access_size" '
        {
            bytes += length($0) + 1
            has_cr = sub(/\r$/, "")
            if ($0 !~ /^[!-~]+$/) exit 1
        }
        END {
            if (NR != 2 || (has_cr && bytes != size)) exit 1
        }
    ' "$access_source" || invalid_access_file
fi

staged_binary=
staged_unit=
config_created=false
user_created=false
group_created=false
reload_attempted=false
start_attempted=false
wants_existed=false
if exists "$wants_dir"; then wants_existed=true; fi

service_has_data() {
    exists "$state_dir" || exists "$private_state_dir" || exists "$runtime_dir" || exists "$private_runtime_dir"
}

rollback() {
    status=$?
    trap - EXIT
    trap '' HUP INT TERM
    set +e
    preserve_installation=false
    if "$start_attempted"; then
        if [ -L "$enable_link" ] && [ "$(readlink "$enable_link")" = "$unit" ]; then
            rm -f "$enable_link" || echo "Could not remove $enable_link." >&2
        fi
        if ! "$wants_existed" && [ -d "$wants_dir" ]; then
            rmdir "$wants_dir" 2>/dev/null
        fi
        if ! systemctl stop "$service"; then
            preserve_installation=true
            echo "Could not stop $service. Its files were kept for recovery." >&2
        else
            # systemd requires an inactive, non-failed unit before cleaning.
            systemctl reset-failed "$service" || echo "Could not reset the failed state of $service." >&2
            if service_has_data && { ! systemctl clean --what=state,runtime "$service" || service_has_data; }; then
                preserve_installation=true
                echo "Could not clean state for $service. Its files were kept for recovery." >&2
            fi
        fi
    fi
    if ! "$preserve_installation"; then
        # Each published file is a hard link to its staging file.
        if [ -n "$staged_unit" ] && [ ! -L "$unit" ] && [ "$unit" -ef "$staged_unit" ]; then
            rm -f "$unit"
        fi
        if [ -n "$staged_binary" ] && [ ! -L "$binary" ] && [ "$binary" -ef "$staged_binary" ]; then
            rm -f "$binary"
        fi
        if "$config_created"; then
            rm -f "$token" "$access_token"
            rmdir "$config_dir"
        fi
        if "$user_created"; then
            userdel vmwatcher || echo 'Could not remove the vmwatcher account.' >&2
        fi
        # Some distributions, such as SUSE, keep the group when the user goes.
        if "$group_created" && getent group vmwatcher >/dev/null; then
            groupdel vmwatcher || echo 'Could not remove the vmwatcher group.' >&2
        fi
        # Others remove an empty group with the user, even one that was here before.
        if [ -n "$existing_group_id" ] && ! getent group vmwatcher >/dev/null; then
            groupadd --system --gid "$existing_group_id" vmwatcher || echo 'Could not restore the vmwatcher group.' >&2
        fi
    fi
    if [ -n "$staged_unit" ]; then rm -f "$staged_unit"; fi
    if [ -n "$staged_binary" ]; then rm -f "$staged_binary"; fi
    if "$reload_attempted"; then
        systemctl daemon-reload || echo 'Could not reload systemd after the failed installation.' >&2
    fi
    exit "$status"
}
trap rollback EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

mkdir -m 0700 "$config_dir"
config_created=true
# DynamicUser adopts a static account of the same name. D-Bus cannot always
# resolve a purely dynamic one, and listing services needs D-Bus.
if ! getent passwd vmwatcher >/dev/null; then
    if ! getent group vmwatcher >/dev/null; then
        groupadd --system vmwatcher
        group_created=true
    fi
    useradd --system --gid vmwatcher --no-create-home --home-dir / --shell /usr/sbin/nologin vmwatcher
    user_created=true
    # A group can still list the name of an account deleted earlier.
    if ! only_own_group; then
        echo 'Other groups already list vmwatcher as a member. Undoing the installation.' >&2
        exit 1
    fi
fi
if [ -n "$access_source" ]; then
    install -m 0600 "$access_source" "$access_token"
    exec 3<&-
fi
staged_binary=$(mktemp "$binary.XXXXXX")
install -m 0755 ./vmwatcher "$staged_binary"
ln -T "$staged_binary" "$binary"
if "$token_stdin"; then
    printf '%s\n' "$supplied" > "$token"
else
    digest=$("$binary" keygen "$token")
fi
staged_unit=$(mktemp "$unit.XXXXXX")
cat > "$staged_unit" <<UNIT
[Unit]
Description=VM Watcher read-only monitoring agent
After=network.target

[Service]
Type=exec
User=vmwatcher
DynamicUser=yes
StateDirectory=vmwatcher
StateDirectoryMode=0700
RuntimeDirectory=vmwatcher
RuntimeDirectoryMode=0700
LoadCredential=agent.token:$token
UNIT
# A systemd credential may be delivered via ACL. Give the agent a private mode-0600
# copy. This happens in ExecStart because ExecStartPre has no credentials before
# systemd 252. The doubled dollar sign leaves the variable to the shell.
copy_credentials="/usr/bin/install -m 0600 \"\$\$CREDENTIALS_DIRECTORY/agent.token\" $runtime_dir/agent.token"
access_arg=
if [ -n "$access_source" ]; then
    cat >> "$staged_unit" <<UNIT
LoadCredential=cloudflare.token:$access_token
UNIT
    copy_credentials="$copy_credentials; /usr/bin/install -m 0600 \"\$\$CREDENTIALS_DIRECTORY/cloudflare.token\" $runtime_dir/cloudflare.token"
    access_arg=" -access-file $runtime_dir/cloudflare.token"
fi
# Read-only access to the system journal for crash and error reports.
if getent group systemd-journal >/dev/null 2>&1; then
    echo 'SupplementaryGroups=systemd-journal' >> "$staged_unit"
else
    echo 'No systemd-journal group found. Crash and log reports will be unavailable.' >&2
fi
cat >> "$staged_unit" <<UNIT
ExecStart=/bin/sh -ec '$copy_credentials; exec $binary run -dir $state_dir -url wss://$1/api/vm/v1 -token-file $runtime_dir/agent.token$access_arg'
Restart=on-failure
RestartSec=10
NoNewPrivileges=yes
ProtectSystem=strict
CapabilityBoundingSet=
UMask=0077

[Install]
WantedBy=multi-user.target
UNIT
chmod 0644 "$staged_unit"
ln -T "$staged_unit" "$unit"
reload_attempted=true
systemctl daemon-reload
start_attempted=true
if ! systemctl enable --now "$service"; then
    echo 'The service could not start. Undoing the installation. See: journalctl -u vmwatcher' >&2
    exit 1
fi
# Type=exec confirms execve, not that configuration and local storage opened.
sleep 2
if ! systemctl is-active --quiet "$service"; then
    echo 'The service stopped right after starting. Undoing the installation. See: journalctl -u vmwatcher' >&2
    exit 1
fi
trap - EXIT HUP INT TERM
rm -f "$staged_unit" "$staged_binary"

if "$token_stdin"; then
    echo 'VM Watcher is installed and running. Check the connection with: journalctl -u vmwatcher'
    exit 0
fi
printf '%s\n' 'Register this digest on your server:' "$digest"
