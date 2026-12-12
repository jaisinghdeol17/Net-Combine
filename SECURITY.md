# Security policy

NetCombine runs with administrator rights and handles all of your network traffic, so security
reports are taken seriously.

## Supported versions

| Version | Supported |
| --- | --- |
| 1.0.x (latest) | ✅ |
| Older | ❌ |

## Reporting a vulnerability

Please **do not** open a public issue for security problems.

Report it privately through GitHub instead:
**[Report a vulnerability](https://github.com/jaisinghdeol17/Net-Combine/security/advisories/new)**
(Security tab → *Report a vulnerability*).

Please include:

- What the issue is and its impact (for example privilege escalation, traffic leaking outside
  NetCombine, or remote code execution)
- Steps to reproduce, or a proof of concept
- NetCombine version and Windows version

You can expect an acknowledgement within 7 days. Once a fix is released, you'll be credited in
the release notes unless you prefer to stay anonymous.

## Verifying downloads

Only download NetCombine from this repository's
[Releases page](https://github.com/jaisinghdeol17/Net-Combine/releases). Every release lists the
SHA-256 checksum of each file. To verify one:

```powershell
Get-FileHash .\NetCombine-Setup.exe -Algorithm SHA256
```
