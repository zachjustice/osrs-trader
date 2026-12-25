# Local HTTPS for RuneLite

How an operator gets RuneLite's Plugin to reach an authenticated `flip web`
over HTTPS with a locally generated CA. Certificate verification stays on: the
Plugin has no skip-verification switch, so a failure is fixed in trust, the
SAN or the origin.

Steps marked *operator step* happen inside the RuneLite client or the browser
it opens, where an agent cannot act.

## 1. Pick one hostname

The hostname must be identical in the certificate's subject alternative name
(SAN), `FLIP_WEB_ORIGIN`, `FLIP_MAIL_ORIGIN` and the origin in the development Plugin build.
The examples use `localhost` and port `8443`; a custom name (for example
`flip.home.lan`) also needs an `/etc/hosts` entry or DNS. An IP address works
only if it is in the SAN as `IP:`.

## 2. Generate the CA and server certificate

Keep this in a private directory; `umask 077` keeps the keys owner-only. The
subshell deliberately stops if either `mkdir` or `cd` fails, before any key is
created, and leaves the caller's current directory unchanged.

```sh
(
set -e
umask 077
TLS_DIR="$HOME/.flip-tls"
mkdir -p "$TLS_DIR"
cd "$TLS_DIR"
HOST=localhost

# CA (valid ~2 years). ca.key can sign certificates for any name: keep it
# here, never copy it to RuneLite, a repo or a shared drive.
openssl genrsa -out ca.key 4096
openssl req -x509 -new -key ca.key -sha256 -days 825 -subj "/CN=QFA local CA" \
  -addext "basicConstraints=critical,CA:TRUE" \
  -addext "keyUsage=critical,keyCertSign,cRLSign" -out ca.pem

# Server key and certificate signed by the CA. The SAN is what clients check.
openssl genrsa -out server.key 2048
openssl req -new -key server.key -subj "/CN=$HOST" -out server.csr
printf 'basicConstraints=CA:FALSE\nkeyUsage=digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:%s\n' "$HOST" > ext.cnf
openssl x509 -req -in server.csr -CA ca.pem -CAkey ca.key -CAcreateserial \
  -days 397 -sha256 -extfile ext.cnf -out server.pem

openssl verify -CAfile ca.pem -verify_hostname "$HOST" server.pem   # server.pem: OK
)
```

Only `ca.pem` (public) is ever imported anywhere. `server.key` goes only to
`flip web`. Delete `server.csr`, `ext.cnf` and `ca.srl` if you like; renew
`server.pem` by repeating the last block with the same CA.

## 3. Configure and start `flip web`

All settings are environment variables; `flip web` takes no flags and refuses
to start (before opening the journal or binding a port) on a missing or
malformed one.

| Variable | Value |
| --- | --- |
| `FLIP_WEB_ADDR` | listener, e.g. `127.0.0.1:8443` |
| `FLIP_WEB_ORIGIN` | `https://localhost:8443`: scheme, host and port only, and it must match what the Plugin and browser use |
| `FLIP_WEB_TLS_CERT_FILE` / `FLIP_WEB_TLS_KEY_FILE` | `~/.flip-tls/server.pem` / `server.key` (PEM; must be a matching pair) |
| `FLIP_WEB_COOKIE_HASH_KEY`, `FLIP_WEB_CSRF_KEY` | 64 hex characters each, e.g. `openssl rand -hex 32` |
| `FLIP_WEB_TRUSTED_PROXIES` | `none`: RuneLite and the browser connect directly, so no peer may set forwarded headers |
| `FLIP_WEB_REFRESH_RECOVERY_KEY_FILE` | absolute path of a private (`chmod 600`) key file **outside** the journal's `data/` directory, e.g. `~/.flip-tls/recovery.keys`; see below |

Mail is optional at startup, but with none set the mail-dependent Account
routes answer 503, and a partial `FLIP_MAIL_*` setting fails startup. The
variables are documented in `internal/mail/config.go`; `FLIP_MAIL_ORIGIN` must
equal `FLIP_WEB_ORIGIN`, and `FLIP_MAIL_SMTP_CA_FILE` trusts a private SMTP
relay, not the Plugin's CA. Keep the SMTP password and keys out of shell
history and of any file under version control.

```sh
( umask 077 && echo "1 $(openssl rand -hex 32)" > ~/.flip-tls/recovery.keys )   # once; see below
export FLIP_WEB_ADDR=127.0.0.1:8443 FLIP_WEB_ORIGIN=https://localhost:8443 \
  FLIP_WEB_TLS_CERT_FILE=$HOME/.flip-tls/server.pem \
  FLIP_WEB_TLS_KEY_FILE=$HOME/.flip-tls/server.key \
  FLIP_WEB_COOKIE_HASH_KEY=$(openssl rand -hex 32) \
  FLIP_WEB_CSRF_KEY=$(openssl rand -hex 32) \
  FLIP_WEB_TRUSTED_PROXIES=none \
  FLIP_WEB_REFRESH_RECOVERY_KEY_FILE=$HOME/.flip-tls/recovery.keys   # generate the keys once and store; new keys invalidate sessions
bin/flip web
# Serving on 127.0.0.1:8443
```

**The refresh recovery key.** When the server rotates a Plugin's saved
connection, it keeps the new credentials for 24 hours, encrypted, so a Plugin
that lost the answer (a timeout, a crash, a closed RuneLite) can fetch them
again without Browser approval. The key file holds one line per key version,
`<version> <64 hex characters>`; `#` comments and blank lines are allowed. The
highest version encrypts; every listed version decrypts. Keep the file out of
the journal directory and out of whatever backs the journal up: a journal copy
plus this key could decrypt those 24-hour results. `flip web` refuses to start
if the file is missing, malformed, readable by group or others, or inside the
journal directory, and it rereads the file on every refresh, so no restart is
needed to rotate.

To rotate, append a higher version, e.g.
`echo "2 $(openssl rand -hex 32)" >> ~/.flip-tls/recovery.keys`, and keep the
old line for at least 24 hours before deleting it. Removing a version earlier,
replacing a version's key, or an unreadable file makes refreshes that need it
answer `503 temporarily_unavailable`; the Plugin keeps its saved connection
and retries, and nothing is revoked. Restore the file and they recover.

Check the port is yours first (`lsof -nP -iTCP:8443 -sTCP:LISTEN`): another
process already listening makes the server fail to bind, and a client may then
talk to that process instead.

## 4. Browser and JVM trust are separate

The Plugin's Connect flow opens its authorization page in a browser. Trusting
`ca.pem` in that browser does **not** make RuneLite trust it; conversely,
importing it into Java does **not** make the browser trust it. Complete both
of the following trust steps before Connect.

### Trust the browser used by Connect (*operator step*)

With `flip web` running, import **only** the public `~/.flip-tls/ca.pem` into
the trust store used by the browser that RuneLite opens for external links.
Never import `ca.key`, `server.key`, `server.csr` or `server.pem` into a
browser.

On macOS, Safari, Chrome and Edge use Keychain Access: import `ca.pem` into
the **System** keychain, then set that certificate's Trust setting to **Always
Trust**. Firefox can use its own store: Settings → Privacy & Security →
Certificates → View Certificates → Authorities → Import, choose `ca.pem`, and
allow it to identify websites. On Windows, use the browser's supported Windows
certificate store; on Linux, use the browser/distribution's documented root
store. Do not use a warning-page exception: it is not durable proof that the
CA is trusted.

Before pressing **Connect**, open the exact `FLIP_WEB_ORIGIN` (for example,
`https://localhost:8443/`) in that same browser. A `303` or `404` response is
fine, but there must be no certificate warning. If a different browser opens
from RuneLite, repeat this check in that browser before starting Connect.

### Identify RuneLite's process and actual JVM home (*operator step*)

The macOS standalone app starts as the native
`/Applications/RuneLite.app/Contents/MacOS/RuneLite` launcher, so its command
does not have to begin with `java`. Do not choose a process merely because its
command mentions RuneLite: development and Plugin-test JVMs can appear in the
same listing. Start by identifying the actual RuneLite window's launcher and,
if it has one, its JVM child by PID/PPID:

```sh
ps -axo pid,ppid,command | grep -Ei '[R]une[Ll]ite|[J]ava'
# Select the PID for the RuneLite window or its child, not a row such as
# .../openjdk/.../bin/java ... com.qualityflippingalgorithm.QfaPluginTest.
PID=12345                         # replace with the selected RuneLite PID
ps -p "$PID" -o pid=,ppid=,command=
```

While that selected process is still running, establish its actual JVM home by
one of these evidence sources. For a JVM PID, runtime properties are the most
direct check (requires `jcmd` from a JDK that can attach to the process):

```sh
jcmd "$PID" VM.system_properties | awk -F= '$1 == "java.home" { print $2 }'
```

For the standalone launcher, or if attach is unavailable, inspect the selected
process's loaded JVM library instead:

```sh
lsof -p "$PID" | grep '/libjvm\.dylib'
# Example standalone result:
# /Applications/RuneLite.app/Contents/Resources/jre/lib/server/libjvm.dylib
```

Set `JRE` to the reported `java.home`, or to the directory before
`/lib/server/libjvm.dylib` in the loaded-library path. Check the exact home and
its trust store *before* backing it up or importing anything:

```sh
JRE=/Applications/RuneLite.app/Contents/Resources/jre  # value proven above
test -x "$JRE/bin/keytool" && test -f "$JRE/lib/security/cacerts"
"$JRE/bin/java" -XshowSettings:properties -version 2>&1 | grep 'java.home ='
"$JRE/bin/keytool" -list -keystore "$JRE/lib/security/cacerts" -storepass changeit >/dev/null
```

Each command must succeed and the printed `java.home` must be `JRE`; otherwise
stop and identify the process again. On Windows, use Task Manager's PID and
parent/process details to identify the RuneLite window, then use the matching
`javaw.exe` runtime's loaded-module path or runtime properties. Cross-check
with `~/.runelite/logs/client_*.log` where available, but do not treat a log or
a default JDK path as proof of the running process.

The macOS standalone app currently has
`/Applications/RuneLite.app/Contents/Resources/jre` (Temurin 17), but this is
only a reference for interpreting the proven path. Launcher-based installs
(Jagex Launcher, Windows `%LOCALAPPDATA%\RuneLite\jre`, Linux AppImage/Flatpak)
differ, so identify rather than assume.

### Import the CA

Back up first, then import with the JRE's own `keytool`. The default password
for a stock `cacerts` is `changeit`.

```sh
JRE=/Applications/RuneLite.app/Contents/Resources/jre   # from the step above
cp "$JRE/lib/security/cacerts" ~/cacerts.backup
"$JRE/bin/keytool" -importcert -alias flip-local-ca -file ~/.flip-tls/ca.pem \
  -keystore "$JRE/lib/security/cacerts" -storepass changeit
# Confirm the SHA-256 fingerprint shown matches `openssl x509 -in ca.pem -noout -fingerprint -sha256`, then answer yes.
"$JRE/bin/keytool" -list -alias flip-local-ca -keystore "$JRE/lib/security/cacerts" -storepass changeit
```

Caveats: the file may be read-only or need administrator rights; a RuneLite
update that replaces its bundled JRE discards the import, so repeat it (and
`-delete -alias flip-local-ca` when you retire the CA). This guide does not
automate this; modifying a trust store is the operator's decision. To rehearse
without touching RuneLite, import into a copy (`cp cacerts /tmp/cacerts-copy`)
and use it with a test client, as in step 6.

## 5. Run the development Plugin against the local origin

From `runelite-plugin`, run
`./gradlew runClient -PserverOrigin=https://localhost:8443`. The development
client runs on Gradle's JDK, so that JDK's trust store must hold the CA, as in
step 4. Released builds ignore `serverOrigin` and always use production.
Confirm the browser-trust check in step 4 has passed, then use the development
Plugin's Connect flow.

After the first approval, closing and reopening RuneLite reconnects silently
for up to 30 days without use (90 days at most after the approval). One case is
shorter: if a renewal reached the server but its answer was lost (a timeout,
a crash, RuneLite closed mid-renewal), the Plugin can finish it for only 24
hours. After that the connection card says **Reconnect required** with "An
interrupted renewal can be finished only within 24 hours", and one Browser
approval reconnects. **Server not reachable** means the saved connection is
kept: check again once the server answers. If Log out says the server could
not confirm it, revoke the Linked device on the website.

A second RuneLite started from the same RuneLite folder shares that connection:
it reconnects silently on start, with no second approval and no new Linked
device, and neither client signs the other out by renewing.

For a real RuneLite smoke test, use a temporary Account and inspect the
connection card and website Linked devices after each step: Connect and read
personal data; close and reopen RuneLite; open a second process from the same
RuneLite folder; leave it asleep past one hour and resume; stop and restart
`flip web`; then Log out and confirm both processes lose personal access.
Repeat with a temporary network outage and verify the card reports the
temporary failure, keeps the saved connection, and resumes without Browser
approval. Revoke the Linked device on the website and confirm **Reconnect
required**. Check that no access or refresh credential appears in RuneLite
configuration, logs, or a diagnostic export. A code test cannot substitute
for this operator-run client check on each supported OS.

## 6. Verify and diagnose

Run these from the shell first; they exercise the same certificate the Plugin
will see. (A `303`/`404` status is fine: any HTTP status means TLS succeeded.)

```sh
curl -sS -o /dev/null -w '%{http_code}\n' --cacert ~/.flip-tls/ca.pem https://localhost:8443/
openssl s_client -connect localhost:8443 -servername localhost \
  -CAfile ~/.flip-tls/ca.pem -verify_return_error </dev/null 2>&1 | grep 'Verif'
```

To test the JVM trust store itself, use a Java client against the exact
`cacerts` (or a copy), not the system one:

```java
// Check.java: java -Djavax.net.ssl.trustStore=... -Djavax.net.ssl.trustStorePassword=changeit Check.java https://localhost:8443/
import java.net.*; import javax.net.ssl.*;
public class Check { public static void main(String[] a) throws Exception {
  System.out.println(((HttpsURLConnection) new URL(a[0]).openConnection()).getResponseCode()); } }
```

(Source-file launch needs a JDK; RuneLite's bundled JRE has no compiler, so run
this with any JDK pointed at RuneLite's `cacerts` via the `-D` flags. That
checks the store's contents, not which JVM RuneLite uses; step 4 does that.)

| Symptom | Cause | Fix |
| --- | --- | --- |
| `PKIX path building failed … unable to find valid certification path` (Java), `unable to get local issuer certificate` (curl) | The client does not trust the CA: not imported into **RuneLite's** JVM, or RuneLite not restarted or its JRE was replaced | Re-identify the JVM, re-import, restart |
| `No subject alternative names matching …` (Java), `no alternative certificate subject name matches target` (curl) | Hostname in the Plugin build’s origin is not in the certificate SAN (for instance `127.0.0.1` against a `DNS:localhost` cert) | Use the SAN name, or re-issue with the right SAN |
| `Request does not match this deployment's canonical origin.` (`origin_mismatch`) | TLS works but the Host/scheme/port differs from `FLIP_WEB_ORIGIN` | Make the Plugin build’s origin and `FLIP_WEB_ORIGIN` identical |
| `invalid deployment configuration for FLIP_WEB_TLS_CERT_FILE/FLIP_WEB_TLS_KEY_FILE: could not load as a matching certificate/key pair` | Wrong path, wrong file (e.g. `ca.key`), or key not for this cert | Point both at `server.pem` and its `server.key` |
| `bind: address already in use` | Another listener on the port | Free it or change `FLIP_WEB_ADDR` and the origin together |
| Expired certificate | `server.pem` (397 days) or CA (825) expired | Re-issue |
