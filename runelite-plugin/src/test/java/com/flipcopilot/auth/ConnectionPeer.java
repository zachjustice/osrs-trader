package com.flipcopilot.auth;

import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.nio.file.Paths;
import java.security.SecureRandom;
import java.time.Duration;
import java.util.HashMap;
import java.util.Map;
import okhttp3.OkHttpClient;

/**
 * Another RuneLite process of the same installation, for
 * {@link CrossProcessConnectionTest}: it runs one {@link SavedConnections}
 * operation against the real private directory and the real refresh client,
 * prints what came back on one line, and exits.
 *
 * <pre>
 * ConnectionPeer &lt;dir&gt; &lt;origin&gt; resume [options]
 * ConnectionPeer &lt;dir&gt; &lt;origin&gt; connect &lt;deviceId&gt; &lt;refresh&gt; [options]
 * ConnectionPeer &lt;dir&gt; &lt;origin&gt; resume-then-forget [options]
 * ConnectionPeer &lt;dir&gt; &lt;origin&gt; resume-then-resume [options]
 * ConnectionPeer &lt;dir&gt; &lt;origin&gt; logout [options]
 * </pre>
 *
 * {@code connect} prints its baseline revision, and {@code resume-then-forget}
 * and {@code resume-then-resume} their first resume, then each waits for one
 * line on standard input before finishing, so the test can let another
 * process act in between; {@code resume-then-resume} then prints whether it
 * sees a logout ({@code SINCE}) and resumes again. {@code logout} prints
 * {@code LOGOUT <result> <removed credential or none>}. Options:
 * {@code --halt=<stage>#<n>} ends the process abruptly
 * ({@link Runtime#halt}, as a crash or kill would: no cleanup, the
 * operating system releases the lock) at the n-th time it reaches a
 * {@link ConnectionStore.Faults} stage or the refresh stages {@code send}
 * (before the request goes out) and {@code answered} (after the answer came
 * back, before anything is saved); {@code --fail=<stage>} throws there
 * instead; {@code --lock-wait=<ms>} replaces {@link SavedConnections#LOCK_WAIT}.
 */
public final class ConnectionPeer
{
	/** The exit status of a deliberate {@code --halt}. */
	static final int HALTED = 86;

	public static void main(String[] args) throws Exception
	{
		ServerOrigin origin = ServerOrigin.parse(args[1]);
		String command = args[2];
		Map<String, String> options = new HashMap<>();
		for (String arg : args)
		{
			// Every option carries "=", which base64url never does, so a
			// positional secret that happens to start with "--" stays positional.
			if (arg.startsWith("--") && arg.contains("="))
			{
				String[] kv = arg.substring(2).split("=", 2);
				options.put(kv[0], kv[1]);
			}
		}
		String halt = options.get("halt");
		String haltStage = halt == null ? null : halt.substring(0, halt.indexOf('#'));
		int haltAt = halt == null ? 0 : Integer.parseInt(halt.substring(halt.indexOf('#') + 1));
		String fail = options.get("fail");
		Map<String, Integer> reached = new HashMap<>();
		ConnectionStore.Faults faults = stage -> {
			int count = reached.merge(stage, 1, Integer::sum);
			if (stage.equals(haltStage) && count == haltAt)
			{
				Runtime.getRuntime().halt(HALTED);
			}
			if (stage.equals(fail))
			{
				throw new IOException("injected");
			}
		};
		OkHttpTokenRefresh http = new OkHttpTokenRefresh(new OkHttpClient());
		TokenRefresher refresher = (o, credential, requestId) -> {
			try
			{
				faults.at("send");
				TokenRefresher.Outcome outcome = http.refresh(o, credential, requestId);
				faults.at("answered");
				return outcome;
			}
			catch (IOException e)
			{
				return TokenRefresher.Outcome.unavailable();
			}
		};
		Duration lockWait = options.containsKey("lock-wait")
			? Duration.ofMillis(Long.parseLong(options.get("lock-wait"))) : SavedConnections.LOCK_WAIT;
		SavedConnections connections = new SavedConnections(new ConnectionStore(Paths.get(args[0]), null, faults),
			refresher, new SecureRandom(), lockWait);
		BufferedReader in = new BufferedReader(new InputStreamReader(System.in, StandardCharsets.UTF_8));
		switch (command)
		{
			case "resume":
				say("STARTED");
				say(describe(connections.resume(origin)));
				break;
			case "connect":
				Long baseline = connections.revision(origin);
				say("BASELINE " + baseline);
				in.readLine();
				say("SAVE " + connections.save(origin, baseline, args[3], args[4], () -> true).result);
				break;
			case "resume-then-resume":
				say(describe(connections.resume(origin)));
				in.readLine();
				say("SINCE " + connections.loggedOutSince(origin).loggedOut);
				say(describe(connections.resume(origin)));
				break;
			case "logout":
				say("STARTED");
				SavedConnections.Logout logout = connections.logout(origin);
				say("LOGOUT " + logout.result + " " + (logout.refreshToken == null ? "none" : logout.refreshToken));
				break;
			case "resume-then-forget":
				say(describe(connections.resume(origin)));
				in.readLine();
				say("FORGET " + connections.forget(origin));
				break;
			default:
				throw new IllegalArgumentException(command);
		}
		// OkHttp's threads would keep the JVM alive for another minute.
		System.exit(0);
	}

	/** {@code RESUME <kind> [<failure>] [<access credential>]}; test credentials are not secrets. */
	private static String describe(SavedConnections.Resume resume)
	{
		return "RESUME " + resume.kind + (resume.failure == null ? "" : " " + resume.failure)
			+ (resume.token == null ? "" : " " + resume.token.value());
	}

	private static void say(String line)
	{
		System.out.println(line);
		System.out.flush();
	}
}
