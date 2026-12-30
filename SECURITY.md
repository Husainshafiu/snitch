# Security

Please report vulnerabilities privately, not in a public issue. On GitHub, open the repository's **Security** page and choose **Report a vulnerability**.

Include the agent's operating system, how you ran it and the steps to reproduce the problem. Leave out real tokens, hostnames and logs from your servers.

Only the latest release receives fixes.

## What the agent is designed to guarantee

- It opens no network port. It makes one outbound connection, over TLS, to the server you configure.
- The server can only send five fixed words: `latest`, `host`, `processes`, `services` and `events`. None takes an argument, and anything else closes the connection. No request changes the VM.
- It never reads process command lines or environment variables.
- It refuses a token file that other users can access on Linux and macOS, including through a macOS access control list. On Windows, limit access with an ACL; the service installer does this for you.

Recognized passwords and tokens in log messages are masked before sending. This cannot catch every secret an application logs, so treat the server's data as sensitive.
