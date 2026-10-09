# Local HTTPS for the RuneLite cutover

How an operator gets RuneLite's Plugin to reach an authenticated `flip web`
over HTTPS with a locally generated CA. Certificate verification stays on:
the Plugin has no skip-verification switch, and this guide adds none.

The cutover itself (real data, Accounts, Plugin approval) is the operator's
job under #204; this only covers the trust path.

**Verified** against the current code (`internal/tradelog/web/security.go`,
`internal/mail/config.go`, `runelite-plugin/.../auth/ServerOrigin.java`) and
with throwaway certificates and a throwaway server, using `openssl`, `curl`,
a Java client and `keytool` from RuneLite's bundled JRE (Temurin 17) on macOS.
**Not verified by an agent:** anything inside a running RuneLite client (the
Plugin's Connect flow, its settings panel, the Jagex Launcher paths). Those
are marked *operator step*.

## 1. Pick one hostname

The hostname must be identical in the certificate's subject alternative name
(SAN), `FLIP_WEB_ORIGIN`, `FLIP_MAIL_ORIGIN` and the Plugin's Server address.
The examples use `localhost` and port `8443`; a custom name (for example
`flip.home.arg`) also needs an `/etc/hosts` entry or DNS. An IP address works
only if it is in the SAN as `IP:`.

## 2. Generate the CA and server certificate

Keep this in a private directory; `umask 077` keeps the keys owner-only.

```sh
umask 077; mkdir -p ~/.flip-tls && cd ~/.flip-tls
HOST=localhost

# CA (valid ~2 years). ca.key can sign certificates for any name: keep it
# here, never copy it to RuneLite, a repo or a shared drive.
openssl genrsa -out ca.key 4096
openssl req -x509 -new -key ca.key -sha256 -days 825 -subj "/CN=Flip local CA" \
  -addext "basicConstraints=critical,CA:TRUE" \
  -addext "keyUsage=critical,keyCertSign,cRLSign" -out ca.pem

# Server key and certificate signed by the CA. The SAN is what clients check.
openssl genrsa -out server.key 2048
openssl req -new -key server.key -subj "/CN=$HOST" -out server.csr
printf 'basicConstraints=CA:FALSE\nkeyUsage=digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:%s\n' "$HOST" > ext.cnf
openssl x509 -req -in server.csr -CA ca.pem -CAkey ca.key -CAcreateserial \
  -days 397 -sha256 -extfile ext.cnf -out server.pem

openssl verify -CAfile ca.pem -verify_hostname "$HOST" server.pem   # server.pem: OK
```

Only `ca.pem` (public) is ever imported anywhere. `server.key` goes only to
`flip web`. Delete `server.csr`, `ext.cnf` and `ca.srl` if you like; renew
`server.pem` by repeating the last block with the same CA.

## 3. Configure and start `flip web`

All settings are environment variables; `flip web` takes no flags and refuses
to start (before opening the journal or binding a port) on a missing or
malformed one. Names below were checked against the code.

| Variable | Value |
| --- | --- |
| `FLIP_WEB_ADDR` | listener, e.g. `127.0.0.1:8443` |
| `FLIP_WEB_ORIGIN` | `https://localhost:8443`: scheme, host and port only, and it must match what the Plugin and browser use |
| `FLIP_WEB_TLS_CERT_FILE` / `FLIP_WEB_TLS_KEY_FILE` | `~/.flip-tls/server.pem` / `server.key` (PEM; must be a matching pair) |
| `FLIP_WEB_COOKIE_HASH_KEY`, `FLIP_WEB_CSRF_KEY` | 64 hex characters each, e.g. `openssl rand -hex 32` |
| `FLIP_WEB_TRUSTED_PROXIES` | optional; leave unset when RuneLite connects directly |

Mail is optional at startup, but with none set the mail-dependent Account
routes answer 503. Setting any `FLIP_MAIL_*` variable requires all of
`FLIP_MAIL_SMTP_HOST`, `_SMTP_PORT`, `_SMTP_USERNAME`, `_SMTP_PASSWORD`,
`_SENDER`, `_ORIGIN` (the same value as `FLIP_WEB_ORIGIN`),
`_EMAIL_HASH_KEY` (64 hex characters) and `_MAX_CONCURRENT_SENDS` (1-256);
`FLIP_MAIL_SMTP_CA_FILE` is the one optional addition (extra roots for a
private SMTP relay; it does not affect the Plugin). The authoritative
reference is the doc comments in `internal/mail/config.go`,
[`architecture.md`](architecture.md#deployment-configuration) and
`bin/flip web --help`. Keep the SMTP password and keys out of shell history
and of any file under version control.

```sh
export FLIP_WEB_ADDR=127.0.0.1:8443 FLIP_WEB_ORIGIN=https://localhost:8443 \
  FLIP_WEB_TLS_CERT_FILE=$HOME/.flip-tls/server.pem \
  FLIP_WEB_TLS_KEY_FILE=$HOME/.flip-tls/server.key \
  FLIP_WEB_COOKIE_HASH_KEY=$(openssl rand -hex 32) \
  FLIP_WEB_CSRF_KEY=$(openssl rand -hex 32)   # generate once and store; new keys invalidate sessions
bin/flip web
# Serving on 127.0.0.1:8443
```

Check the port is yours first (`lsof -nP -iTCP:8443 -sTCP:LISTEN`): another
process already listening makes the server fail to bind, and a client may then
talk to that process instead.

## 4. Browser trust is not JVM trust

Trusting `ca.pem` in your browser or the macOS/Windows keychain does **not**
make RuneLite trust it. The Plugin runs inside RuneLite's Java process, which
uses the Java trust store (`cacerts`) of **the JRE that process runs on**, not
the operating system's. Importing the CA into a JDK you installed for
development (Homebrew `openjdk`, `JAVA_HOME`, `/usr/libexec/java_home`) is
not sufficient unless RuneLite really runs on that JDK.

### Find RuneLite's JVM (*operator step*)

While RuneLite is running, look at its process:

```sh
ps -axo pid,command | grep -i '[r]unelite'      # macOS/Linux: the java path is the first word
```

On Windows use Task Manager's "Open file location" for the `RuneLite.exe` /
`javaw.exe` process. The path ends in `.../bin/java`; the JVM home is two
directories up. Cross-check with `~/.runelite/logs/client_*.log`, where plugins
that log the Java version (for example the HD plugin's "Java version" line) show
which major version is running.

Reference: on the macOS standalone app, the bundled runtime was
`/Applications/RuneLite.app/Contents/Resources/jre` (Temurin 17, containing
`bin/keytool` and `lib/security/cacerts`). Launcher-based installs (Jagex
Launcher, Windows `%LOCALAPPDATA%\RuneLite\jre`, Linux AppImage/Flatpak) differ,
so identify rather than assume.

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

## 5. Point the Plugin at the origin (*operator step*)

In RuneLite's Flip Copilot settings set **Server address** to exactly
`https://localhost:8443` (the `serverOrigin` setting; scheme, host and port
only, no path or credentials, and plain `http` is accepted only for
`127.0.0.1`/`[::1]`). Restart RuneLite after the keystore import so the JVM
re-reads it, then use the Plugin's Connect flow. `FLIP_WEB_LOCAL_USER_ID` is
the old plain-HTTP loopback bridge; do not set it for this path.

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
| `No subject alternative names matching …` (Java), `no alternative certificate subject name matches target` (curl) | Hostname in the Server address is not in the certificate SAN (for instance `127.0.0.1` against a `DNS:localhost` cert) | Use the SAN name, or re-issue with the right SAN |
| `Request does not match this deployment's canonical origin.` (`origin_mismatch`) | TLS works but the Host/scheme/port differs from `FLIP_WEB_ORIGIN` | Make the Server address and `FLIP_WEB_ORIGIN` identical |
| `invalid deployment configuration for FLIP_WEB_TLS_CERT_FILE/FLIP_WEB_TLS_KEY_FILE: could not load as a matching certificate/key pair` | Wrong path, wrong file (e.g. `ca.key`), or key not for this cert | Point both at `server.pem` and its `server.key` |
| `bind: address already in use` | Another listener on the port | Free it or change `FLIP_WEB_ADDR` and the origin together |
| Expired certificate | `server.pem` (397 days) or CA (825) expired | Re-issue |

The first four rows were reproduced against a throwaway server with a
throwaway CA; the Plugin's own error messages for them were not.

## Not covered

No Plugin skip-verification or relaxed-TLS mode exists or is wanted; if
verification fails, fix trust, the SAN or the origin. A real trading journal,
real Accounts and the Plugin approval walk-through remain the operator-run
cutover (#204); a manual smoke test in RuneLite has not been run by this guide.
