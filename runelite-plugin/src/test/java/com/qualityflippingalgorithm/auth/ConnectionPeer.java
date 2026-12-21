package com.qualityflippingalgorithm.auth;

import static net.runelite.http.api.RuneLiteAPI.GSON;

import com.qualityflippingalgorithm.QfaPlugin;
import com.qualityflippingalgorithm.GameSession;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.fill.GeSearchSuggestion;
import com.qualityflippingalgorithm.highlight.LastBuyPriceCache;
import com.qualityflippingalgorithm.highlight.QuoteCache;
import com.qualityflippingalgorithm.offers.OfferTracker;
import com.qualityflippingalgorithm.ui.QfaPanel;
import com.google.gson.Gson;
import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStreamReader;
import java.lang.reflect.Field;
import java.lang.reflect.Proxy;
import java.nio.charset.StandardCharsets;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.security.SecureRandom;
import java.time.Duration;
import java.util.HashMap;
import java.util.Map;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.atomic.AtomicReference;
import javax.swing.SwingUtilities;
import net.runelite.api.Client;
import net.runelite.api.GameState;
import net.runelite.api.events.GameStateChanged;
import net.runelite.client.callback.ClientThread;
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
		SavedConnections connections = new SavedConnections(new ConnectionStore(SessionHarness.pluginPath(Paths.get(args[0])), null, faults),
			refresher, new SecureRandom(), lockWait);
		BufferedReader in = new BufferedReader(new InputStreamReader(System.in, StandardCharsets.UTF_8));
		switch (command)
		{
			case "game-window":
				gameWindow(Paths.get(args[0]), origin, in);
				break;
			case "resume":
				say("STARTED");
				say(describe(connections.resume(origin, () -> true)));
				break;
			case "connect":
				Long baseline = connections.revision(origin, () -> true);
				say("BASELINE " + baseline);
				in.readLine();
				say("SAVE " + connections.save(origin, baseline, args[3], args[4], () -> true).result);
				break;
			case "resume-then-resume":
				say(describe(connections.resume(origin, () -> true)));
				in.readLine();
				say("SINCE " + connections.loggedOutSince(origin).loggedOut);
				say(describe(connections.resume(origin, () -> true)));
				break;
			case "logout":
				say("STARTED");
				SavedConnections.Logout logout = connections.logout(origin);
				say("LOGOUT " + logout.result + " " + (logout.refreshToken == null ? "none" : logout.refreshToken));
				break;
			case "resume-then-forget":
				say(describe(connections.resume(origin, () -> true)));
				in.readLine();
				say("FORGET " + connections.forget(origin));
				break;
			default:
				throw new IllegalArgumentException(command);
		}
		// OkHttp's threads would keep the JVM alive for another minute.
		System.exit(0);
	}

	private static void gameWindow(Path connections, ServerOrigin origin, BufferedReader in) throws Exception
	{
		ScheduledExecutorService work = Executors.newSingleThreadScheduledExecutor();
		LinkedDeviceHints hints = new LinkedDeviceHints(new LinkedDeviceHints.Storage()
		{
			@Override public String get(String key) { return null; }
			@Override public void set(String key, String value) { }
			@Override public void unset(String key) { }
		});
		PluginSession session = new PluginSession(new OkHttpClient(), work, Runnable::run, hints,
			SessionHarness.pluginPath(connections), "Window", view -> { });
		session.configure(origin.toString());
		long deadline = System.nanoTime() + Duration.ofSeconds(15).toNanos();
		while (session.view().phase() != SessionView.Phase.CONNECTED && System.nanoTime() < deadline)
		{
			Thread.sleep(10);
		}
		if (session.view().phase() != SessionView.Phase.CONNECTED)
		{
			throw new AssertionError("window could not resume: " + session.view().phase());
		}

		Client client = (Client) Proxy.newProxyInstance(ConnectionPeer.class.getClassLoader(), new Class<?>[] {Client.class},
			(proxy, method, args) -> {
				if ("getGameState".equals(method.getName())) return GameState.LOGIN_SCREEN;
				return null;
			});
		ClientThread clientThread = new ClientThread()
		{
			@Override public void invokeLater(Runnable runnable) { runnable.run(); }
		};
		QfaPlugin plugin = new QfaPlugin();
		set(plugin, "client", client);
		set(plugin, "clientThread", clientThread);
		set(plugin, "pluginSession", session);
		set(plugin, "sessionPhase", SessionView.Phase.CONNECTED);
		set(plugin, "lastGameState", GameState.LOGGED_IN);
		Field gameSession = QfaPlugin.class.getDeclaredField("gameSession");
		gameSession.setAccessible(true);
		@SuppressWarnings("unchecked")
		AtomicReference<GameSession> current = (AtomicReference<GameSession>) gameSession.get(plugin);
		current.set(GameSession.initial().login().accountRead(1L).membershipRead(14).validate());
		set(plugin, "apiClient", new FlipApiClient(null, new Gson()));
		set(plugin, "offerTracker", new OfferTracker(client, null, GSON));
		set(plugin, "panel", new QfaPanel(() -> { }, window -> { }, tier -> { }));
		set(plugin, "lastBuyPriceCache", new LastBuyPriceCache());
		set(plugin, "quoteCache", new QuoteCache(null));
		set(plugin, "geSearchSuggestion", new GeSearchSuggestion(client, clientThread));
		GameStateChanged logout = new GameStateChanged();
		logout.setGameState(GameState.LOGIN_SCREEN);
		plugin.onGameStateChanged(logout);
		SwingUtilities.invokeAndWait(() -> { });
		if (session.authorization() == null)
		{
			throw new AssertionError("game logout ended the app connection");
		}
		say("GAME_LOGOUT_CONNECTED");
		in.readLine();
		if (session.authorization() != null)
		{
			throw new AssertionError("device sign-out left this window connected");
		}
		say("SIGNED_OUT");
		session.shutdown();
		work.shutdownNow();
	}

	private static void set(Object target, String field, Object value) throws ReflectiveOperationException
	{
		Field declared = target.getClass().getDeclaredField(field);
		declared.setAccessible(true);
		declared.set(target, value);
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
