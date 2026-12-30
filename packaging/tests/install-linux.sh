#!/bin/sh
# Run on Linux with standard coreutils. All installer paths and systemctl calls are isolated.
set -eu
source_installer=$(cd "$(dirname "$0")/.." && pwd)/install-linux.sh
test_root=$(mktemp -d /tmp/vmwatcher-installer.XXXXXX)
trap 'rm -rf "$test_root"' EXIT
export REAL_STAT
REAL_STAT=$(command -v stat)

mkdir "$test_root/bin"
cat > "$test_root/bin/id" <<'STUB'
#!/bin/sh
if [ "$1" = -u ]; then echo 0; else echo "${ACCOUNT_GROUPS:-vmwatcher}"; fi
STUB
cat > "$test_root/bin/stat" <<'STUB'
#!/bin/sh
# The test can run without root. Keep the real file type, permissions and size.
exec "$REAL_STAT" -Lc "%F:${ACCESS_OWNER:-0}:%a:%s" "$3"
STUB
cat > "$test_root/bin/systemctl" <<'STUB'
#!/bin/sh
set -eu
echo "$*" >> "$FIXTURE/systemctl.log"
case "$1" in
    --version) echo 'systemd 247' ;;
    show) echo "${LOAD_STATE:-not-found}" ;;
    daemon-reload)
        [ "$FAIL_AT" != reload ] || [ "$(grep -c '^daemon-reload$' "$FIXTURE/systemctl.log")" -gt 1 ]
        ;;
    enable)
        mkdir -p "$FIXTURE/etc/systemd/system/multi-user.target.wants" \
            "$FIXTURE/var/lib/private/vmwatcher" "$FIXTURE/run/vmwatcher"
        ln -s "$FIXTURE/etc/systemd/system/vmwatcher.service" "$FIXTURE/etc/systemd/system/multi-user.target.wants/vmwatcher.service"
        ln -s "$FIXTURE/var/lib/private/vmwatcher" "$FIXTURE/var/lib/vmwatcher"
        touch "$FIXTURE/var/lib/private/vmwatcher/samples.db" "$FIXTURE/failed"
        [ "$FAIL_AT" != enable ] && [ "$FAIL_AT" != stop ]
        ;;
    is-active) [ "$FAIL_AT" != active ] ;;
    stop) [ "$FAIL_AT" != stop ] ;;
    reset-failed) rm -f "$FIXTURE/failed" ;;
    clean)
        [ ! -e "$FIXTURE/failed" ]
        rm -rf "$FIXTURE/var/lib/vmwatcher" "$FIXTURE/var/lib/private/vmwatcher" "$FIXTURE/run/vmwatcher"
        ;;
    *) exit 1 ;;
esac
STUB
cat > "$test_root/bin/getent" <<'STUB'
#!/bin/sh
case "$1" in
    passwd) [ -e "$FIXTURE/account" ] && echo "vmwatcher:x:995:995::/:${ACCOUNT_SHELL:-/usr/sbin/nologin}" ;;
    group)
        if [ "$2" = vmwatcher ]; then [ -e "$FIXTURE/group" ] && echo vmwatcher:x:995:; exit; fi
        [ "${JOURNAL_GROUP:-present}" = present ] ;;
esac
STUB
cat > "$test_root/bin/useradd" <<'STUB'
#!/bin/sh
[ -e "$FIXTURE/group" ] && [ "$FAIL_AT" != useradd ] && touch "$FIXTURE/account"
STUB
cat > "$test_root/bin/groupadd" <<'STUB'
#!/bin/sh
[ ! -e "$FIXTURE/group" ] && touch "$FIXTURE/group"
STUB
cat > "$test_root/bin/groupdel" <<'STUB'
#!/bin/sh
rm "$FIXTURE/group"
STUB
cat > "$test_root/bin/userdel" <<'STUB'
#!/bin/sh
rm "$FIXTURE/account"
# With USERGROUPS_ENAB, userdel also removes the empty group of the same name.
[ "${USERGROUPS:-no}" = no ] || rm -f "$FIXTURE/group"
STUB
chmod +x "$test_root/bin/"*
export PATH="$test_root/bin:$PATH"

new_fixture() {
    FIXTURE=$test_root/$1
    export FIXTURE
    mkdir -p "$FIXTURE/usr/local/bin" "$FIXTURE/etc/systemd/system" "$FIXTURE/var/lib/private" "$FIXTURE/run/systemd/system"
    sed -e "s|/usr/local/bin/vmwatcher|$FIXTURE/usr/local/bin/vmwatcher|g" \
        -e "s|/etc/|$FIXTURE/etc/|g" -e "s|/var/lib/|$FIXTURE/var/lib/|g" \
        -e "s|/run/|$FIXTURE/run/|g" "$source_installer" > "$FIXTURE/install-linux.sh"
    cat > "$FIXTURE/vmwatcher" <<'STUB'
#!/bin/sh
set -eu
case "$1" in
    --help) exit 0 ;;
    keygen)
        printf '%s\n' sample-agent-token > "$2"
        [ "$FAIL_AT" != keygen ]
        printf '%064d\n' 0
        ;;
    *) exit 1 ;;
esac
STUB
    chmod +x "$FIXTURE/vmwatcher"
}

run_installer() {
    sh "$FIXTURE/install-linux.sh" "$@" > "$FIXTURE/output" 2>&1
}

expect_failure() {
    if "$@"; then
        echo "Unexpected success from $1 in $FIXTURE" >&2
        exit 1
    fi
}

assert_rolled_back() {
    [ -z "$(find "$FIXTURE/usr/local/bin" "$FIXTURE/etc" "$FIXTURE/var/lib" "$FIXTURE/run" -name 'vmwatcher*' -print)" ]
    expect_failure grep -q 'Register this digest' "$FIXTURE/output"
}

export FAIL_AT=
new_fixture host-validation
for host in '' 256.0.0.1 10.0.1 -example.com example-.com example..com .com example.com: example.com:0 \
    example.com:65536 example.com:bogus example.com:443:8443 'https://example.com' \
    'example.com/path' 'example.com;command' "[::1]" "$(printf '%064d' 0).com"; do
    if run_installer "$host"; then
        echo "Accepted invalid endpoint $host" >&2
        exit 1
    else
        [ "$?" -eq 2 ]
    fi
    [ ! -e "$FIXTURE/systemctl.log" ]
    assert_rolled_back
done

new_fixture existing-data
mkdir "$FIXTURE/var/lib/private/vmwatcher"
echo preserved > "$FIXTURE/var/lib/private/vmwatcher/sample"
expect_failure run_installer example.com
[ "$(cat "$FIXTURE/var/lib/private/vmwatcher/sample")" = preserved ]
[ ! -e "$FIXTURE/etc/vmwatcher" ]
expect_failure grep -q enable "$FIXTURE/systemctl.log"

new_fixture loaded-unit
LOAD_STATE=loaded expect_failure run_installer example.com
assert_rolled_back
expect_failure grep -q daemon-reload "$FIXTURE/systemctl.log"

new_fixture credential-validation
access=$FIXTURE/access
printf 'fixture-id\nfixture-secret\n' > "$access"
chmod 0644 "$access"
expect_failure run_installer example.com "$access"
assert_rolled_back
chmod 0600 "$access"
ACCESS_OWNER=1000 expect_failure run_installer example.com "$access"
assert_rolled_back
ln -s "$access" "$FIXTURE/access-link"
expect_failure run_installer example.com "$FIXTURE/access-link"
assert_rolled_back
expect_failure run_installer example.com access
assert_rolled_back
printf 'fixture-id\nfixture secret\n' > "$access"
expect_failure run_installer example.com "$access"
assert_rolled_back

new_fixture success
run_installer 'Example-host.example.:65535'
unit=$FIXTURE/etc/systemd/system/vmwatcher.service
grep -q 'wss://Example-host.example.:65535/api/vm/v1' "$unit"
grep -qx 'Type=exec' "$unit"
grep -qx 'DynamicUser=yes' "$unit"
grep -qx 'ProtectSystem=strict' "$unit"
grep -qx 'SupplementaryGroups=systemd-journal' "$unit"
grep -qx 'User=vmwatcher' "$unit"
[ -e "$FIXTURE/account" ]
expect_failure grep -q cloudflare "$unit"
grep -q 'Register this digest' "$FIXTURE/output"
[ "$("$REAL_STAT" -c %a "$FIXTURE/etc/vmwatcher/agent.token")" = 600 ]
# Before systemd 252 only ExecStart can read credentials.
expect_failure grep -q ExecStartPre "$unit"
grep -Fq "ExecStart=/bin/sh -ec '/usr/bin/install -m 0600 \"\$\$CREDENTIALS_DIRECTORY/agent.token\" $FIXTURE/run/vmwatcher/agent.token; exec $FIXTURE/usr/local/bin/vmwatcher run " "$unit"

new_fixture windows-token
printf '%064d\r\n' 7 | run_installer --token-stdin example.com
[ "$(cat "$FIXTURE/etc/vmwatcher/agent.token")" = "$(printf '%064d' 7)" ]

new_fixture supplied-token
supplied=$(printf '%064d' 7)
printf '%s\n' "$supplied" | run_installer --token-stdin example.com
[ "$(cat "$FIXTURE/etc/vmwatcher/agent.token")" = "$supplied" ]
[ "$("$REAL_STAT" -c %a "$FIXTURE/etc/vmwatcher/agent.token")" = 600 ]
expect_failure grep -q "$supplied" "$FIXTURE/output" "$FIXTURE/etc/systemd/system/vmwatcher.service"
expect_failure grep -q 'Register this digest' "$FIXTURE/output"
new_fixture invalid-token
for supplied in '' short "$(printf '%065d' 7)" "$(printf '%063dg' 7)"; do
    printf '%s\n' "$supplied" > "$FIXTURE/supplied"
    expect_failure run_installer --token-stdin example.com < "$FIXTURE/supplied"
    assert_rolled_back
    [ ! -e "$FIXTURE/systemctl.log" ]
done

new_fixture no-journal-group
JOURNAL_GROUP=absent run_installer example.com
expect_failure grep -q SupplementaryGroups "$FIXTURE/etc/systemd/system/vmwatcher.service"

new_fixture access-success
access=$FIXTURE/access
printf 'fixture-id\r\nfixture-secret' > "$access"
chmod 0600 "$access"
run_installer '127.0.0.1:1' "$access"
unit=$FIXTURE/etc/systemd/system/vmwatcher.service
grep -q "^LoadCredential=cloudflare.token:$FIXTURE/etc/vmwatcher/cloudflare.token$" "$unit"
grep -Fq '$$CREDENTIALS_DIRECTORY/cloudflare.token' "$unit"
grep -Fq -- "-access-file $FIXTURE/run/vmwatcher/cloudflare.token" "$unit"
cmp "$access" "$FIXTURE/etc/vmwatcher/cloudflare.token"
[ "$("$REAL_STAT" -c %a "$FIXTURE/etc/vmwatcher/cloudflare.token")" = 600 ]
expect_failure grep -q 'fixture-secret' "$unit" "$FIXTURE/output"

for failure in useradd keygen reload enable active; do
    new_fixture "fail-$failure"
    access=$FIXTURE/access
    printf 'fixture-id\nfixture-secret\n' > "$access"
    chmod 0600 "$access"
    mkdir "$FIXTURE/etc/systemd/system/multi-user.target.wants"
    ln -s /unused "$FIXTURE/etc/systemd/system/multi-user.target.wants/unrelated.service"
    FAIL_AT=$failure expect_failure run_installer example.com "$access"
    assert_rolled_back
    [ -L "$FIXTURE/etc/systemd/system/multi-user.target.wants/unrelated.service" ]
    [ -f "$access" ]
    [ ! -e "$FIXTURE/account" ]
    [ ! -e "$FIXTURE/group" ]
done

new_fixture leftover-group
touch "$FIXTURE/group"
FAIL_AT=active expect_failure run_installer example.com
assert_rolled_back
[ -e "$FIXTURE/group" ]
USERGROUPS=yes FAIL_AT=active expect_failure run_installer example.com
grep -q 'stopped right after starting' "$FIXTURE/output"
[ -e "$FIXTURE/group" ]
run_installer example.com
[ -e "$FIXTURE/account" ]
[ "$(grep -c '^daemon-reload$' "$test_root/fail-reload/systemctl.log")" -eq 2 ]
grep -qx 'clean --what=state,runtime vmwatcher.service' "$test_root/fail-enable/systemctl.log"

new_fixture stale-membership
ACCOUNT_GROUPS='vmwatcher docker' expect_failure run_installer example.com
grep -q 'already list vmwatcher' "$FIXTURE/output"
assert_rolled_back
[ ! -e "$FIXTURE/account" ]
expect_failure grep -q enable "$FIXTURE/systemctl.log"

new_fixture existing-account
touch "$FIXTURE/account"
FAIL_AT=active expect_failure run_installer example.com
assert_rolled_back
[ -e "$FIXTURE/account" ]
rm -f "$FIXTURE/systemctl.log"
ACCOUNT_SHELL=/bin/bash expect_failure run_installer example.com
expect_failure grep -Eq 'reload|enable' "$FIXTURE/systemctl.log"
grep -q 'unrelated vmwatcher account' "$FIXTURE/output"
for groups in root 'vmwatcher docker'; do
    ACCOUNT_GROUPS=$groups expect_failure run_installer example.com
    grep -q 'belongs to other groups' "$FIXTURE/output"
done
expect_failure grep -Eq 'reload|enable' "$FIXTURE/systemctl.log"
assert_rolled_back

new_fixture rollback-stop-failed
FAIL_AT=stop expect_failure run_installer example.com
[ -e "$FIXTURE/etc/systemd/system/vmwatcher.service" ]
[ ! -L "$FIXTURE/etc/systemd/system/multi-user.target.wants/vmwatcher.service" ]
grep -q 'Its files were kept for recovery' "$FIXTURE/output"
expect_failure grep -q 'Register this digest' "$FIXTURE/output"

echo 'VM Watcher installer fixtures passed.'
