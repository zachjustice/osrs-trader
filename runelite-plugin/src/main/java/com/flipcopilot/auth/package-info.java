/**
 * Browser authorization for the fixed public client {@code flip-runelite}:
 * Authorization Code + S256 PKCE through the external Browser and one
 * short-lived numeric-loopback callback. {@link com.flipcopilot.auth.BrowserAuthorization}
 * is the entry point; the rest is its parts.
 *
 * Invariants:
 * <ul>
 * <li>The listener binds only explicit {@code 127.0.0.1} then {@code [::1]},
 * port 0, never a wildcard or a name. It answers {@code GET /callback} only,
 * and only a callback with exactly {@code state} and one {@code code} or
 * {@code error} wins. Everything else gets a small generic answer and leaves
 * the attempt alive. It stops on every terminal outcome.</li>
 * <li>One attempt at a time, each with its own id. Anything that arrives after
 * its attempt ended or was superseded finds another current attempt and does
 * nothing.</li>
 * <li>The verifier, code and bearer token are never logged, printed, written
 * to configuration or a file, or put in a status, and neither is state outside
 * the authorization URL. RuneLite's own {@code LinkBrowser} logs that URL, so
 * state and the S256 challenge can reach the RuneLite log. That is accepted:
 * state is a two-minute CSRF nonce and local logs are outside this threat
 * model. The bearer lives in {@code BrowserAuthorization} memory only and
 * there is no fallback store.</li>
 * <li>The exchange sends the five grant fields over HTTPS and nothing else: no
 * cookie, Account id, client secret or requested owner. It follows no
 * redirect.</li>
 * <li>The only value kept between runs is the non-secret Linked device ID
 * ({@link com.flipcopilot.auth.LinkedDeviceHints}). It is an untrusted hint:
 * this package reads it and never writes it, and a refused hint never selects
 * another identity.</li>
 * </ul>
 *
 * Deliberately not here: the Sidebar, the {@code /api/me} binding, the origin
 * setting and logout calls to the server (issues #196 and #197).
 */
package com.flipcopilot.auth;
