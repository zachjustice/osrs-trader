package com.qualityflippingalgorithm.ui;

import static com.qualityflippingalgorithm.ui.SidebarFixture.DEVICE;

import com.qualityflippingalgorithm.PersonalQuotes;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.FlipStats;
import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.PersonalQuote;
import com.qualityflippingalgorithm.api.SellGuidance;
import com.qualityflippingalgorithm.api.ShortlistItem;
import com.qualityflippingalgorithm.auth.PluginIdentity;
import com.qualityflippingalgorithm.auth.SessionView;
import com.qualityflippingalgorithm.auth.SessionViews;
import com.google.gson.Gson;
import java.awt.Container;
import java.awt.Graphics2D;
import java.awt.image.BufferedImage;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.FutureTask;
import javax.imageio.ImageIO;
import javax.swing.JScrollPane;
import javax.swing.LookAndFeel;
import javax.swing.SwingUtilities;
import javax.swing.UIManager;
import net.runelite.client.ui.laf.RuneLiteLAF;

/**
 * Paint the Sidebar without a live client. Append -details to a Trade mode
 * to open More details, then -bottom to inspect the end of a scrolled page.
 */
public class PanelPreview
{
	private static final int WIDTH = 242;
	private static final int HEIGHT = 600;

	static final List<String> MODES = modes();

	private static List<String> modes()
	{
		List<String> states = new ArrayList<>(List.of(
			"access-inactive", "account", "account-offline", "character-offline", "confirm", "empty",
			"exhausted-sell", "exhausted-sell-long", "exhausted-upgrade", "history", "holding",
			"long-account", "not-connected", "offline", "overview", "pending", "quote-loading",
			"quote-not-askable", "quote-offline", "quote-refused", "recommendations-pending",
			"sell-offline", "sell-previous", "session-approve", "session-connect", "session-device",
			"session-finishing", "session-invalid", "session-missing", "session-paused",
			"session-preparing", "session-protocol", "session-reconnect", "session-resuming",
			"session-signed-out", "session-storage", "session-unreachable", "slots-active", "slots-filled",
			"slots-member", "slots-open", "stale-empty", "stale-sell", "stats", "stats-empty",
			"stats-even", "stats-large", "stats-loss", "stats-no-cost", "stats-offline", "stats-pending",
			"stats-unavailable", "stats-volume", "unsupported"));
		for (String expandable : List.of(
			"billing-grace", "candidate", "candidate-dropped", "check-offline", "collection",
			"decision-refused", "dropped-pending", "dropped-refused", "history-held", "history-item",
			"history-trades", "large-order", "long-shortcut", "offline-session", "offline-stale", "price",
			"quantity", "quote", "quote-capped", "quote-loss", "quote-previous", "quote-unpriced", "renew",
			"requote-pending", "search", "session-connected", "stale", "stale-dropped", "unresolved"))
		{
			states.add(expandable);
			states.add(expandable + "-details");
		}
		List<String> modes = new ArrayList<>();
		for (String state : states)
		{
			modes.add(state);
			modes.add(state + "-bottom");
		}
		return List.copyOf(modes);
	}

	public static void main(String[] args) throws Exception
	{
		Path out = Path.of(args[0]);
		String mode = args.length > 1 ? args[1] : "candidate";
		if ("list".equals(mode))
		{
			MODES.forEach(System.out::println);
			return;
		}
		boolean all = "all".equals(mode);
		if (!all && !MODES.contains(mode))
		{
			throw new IllegalArgumentException("Unknown Sidebar mode '" + mode + "'. Use -Pmode=list.");
		}
		if (all)
		{
			Files.createDirectories(out);
		}
		onEdt(() -> {
			for (String name : all ? MODES : List.of(mode))
			{
				Path target = all ? out.resolve(name + ".png") : out;
				ImageIO.write(paint(layout(name)), "png", target.toFile());
			}
		});
		System.out.println("wrote " + out);
	}

	@FunctionalInterface
	interface PreviewAction
	{
		void run() throws Exception;
	}

	static void onEdt(PreviewAction action) throws Exception
	{
		FutureTask<Void> task = new FutureTask<>(() -> {
			LookAndFeel previous = UIManager.getLookAndFeel();
			try
			{
				UIManager.setLookAndFeel(new RuneLiteLAF());
				action.run();
				return null;
			}
			finally
			{
				UIManager.setLookAndFeel(previous);
			}
		});
		SwingUtilities.invokeAndWait(task);
		task.get();
	}

	static java.util.List<ShortlistItem> options()
	{
		return java.util.List.of(option(561, "Nature rune", 158, 167, 1232, 6810, 0.64),
			option(385, "Shark", 914, 952, 507, 7490, 0.88),
			option(892, "Rune arrow", 42, 45, 11000, 21272, 2.8),
			option(555, "Water rune", 5, 6, 49355, 33334, 4.5));
	}

	private static ShortlistItem option(int id, String name, int buy, int sell, int qty, int profit, double hours)
	{
		return new Gson().fromJson("{\"item_id\":" + id + ",\"name\":\"" + name + "\",\"buy\":" + buy
			+ ",\"sell\":" + sell + ",\"qty\":" + qty + ",\"e_profit\":" + profit
			+ ",\"net_unit\":6,\"expected_bought\":1191,\"expected_sold\":1140,\"score\":10640,"
			+ "\"remaining_buy_limit\":15000,\"slot_hours\":" + hours + "}", ShortlistItem.class);
	}

	static Container layout(String mode) throws Exception
	{
		boolean bottom = mode.endsWith("-bottom");
		if (bottom)
		{
			mode = mode.substring(0, mode.length() - "-bottom".length());
		}
		boolean details = mode.endsWith("-details");
		if (details)
		{
			mode = mode.substring(0, mode.length() - "-details".length());
		}
		Gson gson = new Gson();
		ShortlistItem item = gson.fromJson("{\"item_id\":561,\"name\":\"Nature rune\",\"buy\":158,\"sell\":167,"
			+ "\"qty\":1232,\"net_unit\":7.2,\"e_profit\":8640,\"score\":21400,\"insta_buy\":167,"
			+ "\"insta_sell\":156,\"last_buy_price\":155,\"last_sell_price\":null,"
			+ "\"full_qty\":4800,\"remaining_buy_limit\":16768}", ShortlistItem.class);

		ItemQuote quote = gson.fromJson("{\"item_id\":1965,\"name\":\"Cabbage\","
			+ "\"buy\":2,\"sell\":4,\"qty\":11000,\"net_unit\":1.8,\"e_profit\":19800,\"score\":4100,"
			+ "\"rejected\":\"volume_concentration\",\"insta_buy\":4,\"insta_sell\":2,"
			+ "\"last_buy_price\":3,\"last_sell_price\":5,"
			+ "\"full_qty\":11000,\"remaining_buy_limit\":25000}", ItemQuote.class);

		// No fitted plan at all (buy/sell/qty/net_unit/e_profit/score all null)
		// -- exercises the "unprofitable/no-history item still shows insta
		// prices and the rejection reason" path in showViewingQuote.
		ItemQuote unpricedQuote = gson.fromJson("{\"item_id\":1953,\"name\":\"Cabbage seed\","
			+ "\"buy\":null,\"sell\":null,\"qty\":null,\"net_unit\":null,\"e_profit\":null,\"score\":null,"
			+ "\"rejected\":\"coverage\",\"insta_buy\":6,\"insta_sell\":3,"
			+ "\"last_buy_price\":null,\"last_sell_price\":null,"
			+ "\"full_qty\":null,\"remaining_buy_limit\":9000}", ItemQuote.class);

		com.qualityflippingalgorithm.api.TaxConfigCache taxConfigCache = new com.qualityflippingalgorithm.api.TaxConfigCache();
		taxConfigCache.set(new com.qualityflippingalgorithm.api.TaxConfig(0.02d, 5_000_000L, 50,
			java.util.Collections.emptyList()));

		// Two lots an hour apart, so the "stats" mode exercises a range that
		// holds some of the log rather than all of it.
		long now = HistorySample.NOW;
		FlipStats stats = gson.fromJson("{\"items\":[{\"lots\":["
			+ "{\"sell_completed_at_ms\":" + (now - 600_000L) + ",\"profit\":8640,\"buy_cost\":194600},"
			+ "{\"sell_completed_at_ms\":" + (now - 7_200_000L) + ",\"profit\":-1200,\"buy_cost\":80000}"
			+ "]}]}", FlipStats.class);

		QfaPanel panel = new QfaPanel(() -> {}, () -> {}, window -> {}, tier -> {}, () -> {}, null, taxConfigCache,
			itemId -> itemId == 561 ? 155L : null);
		panel.setSkipHotkey("long-shortcut".equals(mode) ? "Ctrl+Alt+Shift+Page Down" : "Tab");
		SidebarFixture.connect(panel);
		if (!"stats-pending".equals(mode) && !"stats-unavailable".equals(mode))
		{
			panel.showStats(StatsWindow.H24, StatsLedger.of(stats).slice(0L));
		}
		if ("holding".equals(mode))
		{
			FlipStats purchases = gson.fromJson("{\"held_buys\":[{\"item_id\":561,\"bought\":600,"
				+ "\"remaining\":400,\"cost\":376000}]}", FlipStats.class);
			panel.showSale(561, "Nature rune", 927, purchases.getHeldBuys(), com.qualityflippingalgorithm.GeContext.Prompt.PRICE);
		}
		else if ("account".equals(mode) || "long-account".equals(mode))
		{
			if ("long-account".equals(mode))
			{
				panel.showSession(SessionViews.bound(SessionView.Phase.CONNECTED,
					"Long Account Name With Many Characters", PluginIdentity.AccountStatus.ACTIVE, DEVICE, null));
			}
			panel.navigate(SidebarPage.ACCOUNT);
		}
		else if ("character-offline".equals(mode))
		{
			panel.showCharacter(null);
			panel.showGameContext(ConnectionCard.Context.CHECK_FAILED);
		}
		else if ("check-offline".equals(mode) || "account-offline".equals(mode))
		{
			showBuy(panel, item);
			panel.showGameContext(ConnectionCard.Context.CHECK_FAILED);
			if ("account-offline".equals(mode))
			{
				panel.navigate(SidebarPage.ACCOUNT);
			}
		}
		else if ("confirm".equals(mode))
		{
			panel.showCharacter(ConnectionCardTest.detection("character-detection-response-confirmation.json"));
		}
		else if ("pending".equals(mode) || "unsupported".equals(mode))
		{
			panel.showGameContext("pending".equals(mode)
				? ConnectionCard.Context.IDENTIFICATION_PENDING : ConnectionCard.Context.UNSUPPORTED_MODE);
		}
		else if ("renew".equals(mode))
		{
			showBuy(panel, item);
			panel.showSession(SessionViews.renewing(SessionView.Phase.UNREACHABLE, SessionView.Outcome.NONE));
		}
		else if ("price".equals(mode) || "quantity".equals(mode))
		{
			panel.showViewingCandidate(item);
			panel.setPrompt("price".equals(mode) ? com.qualityflippingalgorithm.GeContext.Prompt.PRICE
				: com.qualityflippingalgorithm.GeContext.Prompt.QUANTITY);
		}
		else if ("search".equals(mode))
		{
			java.util.List<ShortlistItem> choices = options();
			panel.showSearch(choices.get(0), choices, ignored -> { });
			panel.setSkipTarget(choices.get(0));
		}
		else if ("overview".equals(mode))
		{
			panel.showAlternatives(options(), 561, ignored -> { });
			panel.setSkipTarget(item);
		}
		else if ("large-order".equals(mode))
		{
			showBuy(panel, gson.fromJson("{\"item_id\":22296,\"name\":\"Staff of light (or) (uncharged)\","
				+ "\"buy\":123456789,\"sell\":130000000,\"qty\":48,\"net_unit\":3943211,"
				+ "\"e_profit\":189274128,\"score\":123456789,\"insta_buy\":130000000,\"insta_sell\":123456789,"
				+ "\"last_buy_price\":122986588,\"last_sell_price\":131456789,"
				+ "\"full_qty\":48,\"remaining_buy_limit\":48}", ShortlistItem.class));
		}
		else if ("quote-loss".equals(mode))
		{
			panel.showViewingQuote(gson.fromJson("{\"item_id\":385,\"name\":\"Shark\","
				+ "\"buy\":940,\"sell\":927,\"qty\":400,\"net_unit\":-31,\"e_profit\":-12400,\"score\":-8000,"
				+ "\"rejected\":\"profit\",\"insta_buy\":949,\"insta_sell\":926,"
				+ "\"full_qty\":400,\"remaining_buy_limit\":1200}", ItemQuote.class));
		}
		else if ("quote-capped".equals(mode))
		{
			try (InputStreamReader json = new InputStreamReader(
				PanelPreview.class.getResourceAsStream("/contract/quote-response-capped-zero.json"), StandardCharsets.UTF_8))
			{
				panel.showViewingQuote(ItemQuote.of(gson.fromJson(json, PersonalQuote.class)));
			}
		}
		else if ("quote-previous".equals(mode))
		{
			panel.showPreviousViewingQuote(quote, PersonalQuotes.Failure.UNREACHABLE);
		}
		else if ("quote".equals(mode))
		{
			panel.showViewingQuote(quote);
		}
		else if ("quote-unpriced".equals(mode))
		{
			panel.showViewingQuote(unpricedQuote);
		}
		else if ("empty".equals(mode) || "stale-empty".equals(mode))
		{
			panel.showNoCandidates();
			panel.setStale("stale-empty".equals(mode));
			// Nothing to trade and nothing traded: the card's own empty state,
			// which must read as "no flip closed", not as "you made 0 gp".
			panel.showStats(StatsWindow.SESSION, StatsLedger.empty().slice(0L));
		}
		else if ("slots-member".equals(mode))
		{
			panel.setOffers(OfferFixtures.member(), true);
			panel.showAllSlotsFilled();
		}
		else if ("slots-filled".equals(mode) || "slots-active".equals(mode) || "slots-open".equals(mode))
		{
			panel.setOffers("slots-active".equals(mode) ? OfferFixtures.active() : OfferFixtures.collectedSoon(), true);
			panel.showAllSlotsFilled();
			if ("slots-open".equals(mode))
			{
				SidebarFixture.visible(panel, javax.swing.JToggleButton.class).get(1).doClick(0);
			}
		}
		else if ("collection".equals(mode))
		{
			panel.setOffers(OfferFixtures.collectedSoon().subList(0, 2), false);
			showBuy(panel, item);
		}
		else if ("recommendations-pending".equals(mode) || "offline".equals(mode))
		{
			panel.showRecommendationsPending();
			if ("offline".equals(mode))
			{
				panel.showPersonalUnreachable();
			}
		}
		else if ("offline-session".equals(mode) || "offline-stale".equals(mode))
		{
			showBuy(panel, item);
			panel.setStale("offline-stale".equals(mode));
			panel.showPersonalUnreachable();
		}
		else if ("quote-loading".equals(mode))
		{
			panel.showViewingQuoteLoading(3);
		}
		else if ("quote-offline".equals(mode))
		{
			panel.showViewingQuoteUnavailable(3, PersonalQuotes.Failure.UNREACHABLE);
			panel.showQuoteUnreachable();
		}
		else if ("quote-refused".equals(mode) || "quote-not-askable".equals(mode))
		{
			panel.showViewingQuoteUnavailable(3, "quote-refused".equals(mode)
				? PersonalQuotes.Failure.REFUSED : PersonalQuotes.Failure.NOT_ASKABLE);
		}
		else if ("not-connected".equals(mode))
		{
			panel.showSession(sessionView("reconnect"));
			panel.showNotConnected();
		}
		else if ("exhausted-sell-long".equals(mode))
		{
			panel.showSellGuidance(java.util.List.of(
				gson.fromJson("{\"item_id\":22296,\"name\":\"Staff of light (or) (uncharged)\","
					+ "\"units\":48,\"active_buy_offers\":2,\"sell\":130000000}", SellGuidance.class),
				gson.fromJson("{\"item_id\":561,\"name\":\"Nature rune\",\"units\":123456789,"
					+ "\"active_buy_offers\":0,\"sell\":null}", SellGuidance.class)));
		}
		else if ("exhausted-sell".equals(mode) || "sell-offline".equals(mode)
			|| "stale-sell".equals(mode) || "sell-previous".equals(mode))
		{
			// The Free allowance is spent and counted buys still need a sell.
			boolean previous = "sell-previous".equals(mode);
			panel.showSellGuidance(java.util.List.of(
				gson.fromJson("{\"item_id\":555,\"name\":\"Water rune\",\"units\":12000,\"active_buy_offers\":0,\"sell\":7}",
					SellGuidance.class),
				gson.fromJson("{\"item_id\":561,\"name\":\"Nature rune\",\"units\":0,\"active_buy_offers\":1,\"sell\":null}",
					SellGuidance.class)), id -> previous && id == 555);
			panel.setStale("stale-sell".equals(mode));
			if ("sell-offline".equals(mode))
			{
				panel.showPersonalUnreachable();
			}
		}
		else if ("exhausted-upgrade".equals(mode))
		{
			panel.showAccessGuide(AccessGuide.exhausted(now + 5 * 60 * 60 * 1000L, null));
		}
		else if ("access-inactive".equals(mode))
		{
			CharacterDetection inactive = ConnectionCardTest.detection("character-detection-response-inactive.json");
			panel.showCharacter(inactive);
			panel.showAccessGuide(AccessGuide.inactive(inactive.character().currentAccess()));
		}
		else if ("billing-grace".equals(mode))
		{
			// A failed renewal keeps paid advice until its deadline.
			panel.showBillingNotice(AccessGuide.notice(ConnectionCardTest.access("paid", null, null,
				ConnectionCardTest.notice("renewal_grace", now + 6L * 24 * 60 * 60 * 1000), 3)));
			showBuy(panel, item);
		}
		else if ("decision-refused".equals(mode))
		{
			showBuy(panel, item);
			panel.showDecisionNotice("The server refused this choice.");
		}
		else if ("unresolved".equals(mode))
		{
			// Acknowledged evidence the server kept without counting it.
			panel.showUnresolvedEvidence(2);
			showBuy(panel, item);
		}
		else if ("history-held".equals(mode))
		{
			panel.showLedger(StatsWindow.W1, HeldHistorySample.ledger(HeldHistorySample.PARTIAL),
				HistorySample.NOW, HistorySample.NOW);
			panel.openHistory(385, "Shark");
		}
		else if (mode.startsWith("history"))
		{
			panel.showLedger(StatsWindow.W1, HistorySample.ledger(), HistorySample.NOW, HistorySample.NOW);
			panel.navigate(SidebarPage.HISTORY);
			if ("history-item".equals(mode))
			{
				panel.openHistory(12, "Rune arrow");
			}
			else if ("history-trades".equals(mode))
			{
				SidebarFixture.button(panel, "Trades").doClick(0);
			}
		}
		else if ("stats".equals(mode) || mode.startsWith("stats-"))
		{
			showBuy(panel, item);
			showStats(panel, mode, stats, now);
			panel.navigate(SidebarPage.STATS);
			if ("stats-volume".equals(mode))
			{
				SidebarFixture.button(panel, "Units sold").doClick(0);
			}
		}
		else if ("stale".equals(mode))
		{
			showBuy(panel, item);
			panel.setStale(true);
		}
		else if (mode.startsWith("session-"))
		{
			showBuy(panel, item);
			panel.showSession(sessionView(mode.substring("session-".length())));
		}
		else if ("requote-pending".equals(mode))
		{
			panel.showPreviousQuote(quote, null);
			panel.setSkipTarget(gson.fromJson("{\"item_id\":1965,\"name\":\"Cabbage\"}", ShortlistItem.class));
		}
		else if ("dropped-pending".equals(mode) || "dropped-refused".equals(mode))
		{
			panel.showDroppedCandidate(item, "dropped-refused".equals(mode) ? PersonalQuotes.Failure.REFUSED : null);
			panel.setSkipTarget(item);
		}
		else if ("candidate-dropped".equals(mode) || "stale-dropped".equals(mode))
		{
			// The pinned candidate has dropped out of the live
			// response (a filter it now fails) -- the card stays up, priced
			// from an on-demand quote instead, with the rejection reason
			// shown as the caveat.
			panel.showCandidateFromQuote(quote);
			panel.setSkipTarget(gson.fromJson("{\"item_id\":1965,\"name\":\"Cabbage\"}", ShortlistItem.class));
			panel.setStale("stale-dropped".equals(mode));
		}
		else if ("candidate".equals(mode) || "long-shortcut".equals(mode))
		{
			showBuy(panel, item);
		}
		else
		{
			throw new IllegalArgumentException("No preview for " + mode);
		}

		// The open offer can differ from the buy that Skip still targets.
		if (mode.startsWith("quote"))
		{
			panel.setSkipTarget(item);
		}

		// Lay out the same scroll pane and pinned header RuneLite mounts, even in headless CI.
		Container content = panel.getWrappedPanel();
		if (details && mode.startsWith("history"))
		{
			SidebarFixture.visible(panel, javax.swing.AbstractButton.class).stream()
				.filter(b -> String.valueOf(b.getText()).endsWith("Details")).findFirst().orElseThrow().doClick(0);
		}
		else if (details)
		{
			SidebarFixture.button(content, "More details").doClick(0);
		}
		content.setSize(WIDTH, HEIGHT);
		SidebarFixture.layout(content);
		if (bottom)
		{
			JScrollPane scroll = SidebarFixture.visible(content, JScrollPane.class).get(0);
			scroll.getVerticalScrollBar().setValue(scroll.getVerticalScrollBar().getMaximum());
			SidebarFixture.layout(content);
		}

		return content;
	}

	private static BufferedImage paint(Container content)
	{
		BufferedImage image = new BufferedImage(WIDTH, HEIGHT, BufferedImage.TYPE_INT_ARGB);
		Graphics2D g = image.createGraphics();
		try
		{
			content.printAll(g);
			return image;
		}
		finally
		{
			g.dispose();
		}
	}

	private static void showBuy(QfaPanel panel, ShortlistItem item)
	{
		panel.showCandidate(item);
		panel.setSkipTarget(item);
	}

	private static void showStats(QfaPanel panel, String mode, FlipStats stats, long now)
	{
		switch (mode)
		{
			case "stats":
			case "stats-volume":
				panel.showLedger(StatsWindow.W1, HistorySample.ledger(), HistorySample.NOW, HistorySample.NOW);
				break;
			case "stats-loss":
				panel.showStats(StatsWindow.H12, new StatsView(-12_400, 4, 376_000));
				break;
			case "stats-even":
				panel.showStats(StatsWindow.H24, new StatsView(0, 2, 10_000));
				break;
			case "stats-no-cost":
				panel.showStats(StatsWindow.SESSION, new StatsView(1_250, 1, 0));
				break;
			case "stats-large":
				panel.showStats(StatsWindow.ALL, new StatsView(12_345_678_901L, 121_344, 2_000_000_000_000L));
				break;
			case "stats-empty":
				panel.showStats(StatsWindow.W1, StatsLedger.empty().slice(0));
				break;
			case "stats-unavailable":
				panel.showStatsUnavailable(StatsWindow.SESSION);
				panel.showPortfolioUnreachable();
				break;
			case "stats-offline":
				panel.showPortfolioUnreachable();
				break;
			case "stats-pending":
				break;
			default:
				throw new IllegalArgumentException("Unknown Stats mode " + mode);
		}
	}

	private static SessionView sessionView(String state)
	{
		switch (state)
		{
			case "missing":
				return SessionViews.noOrigin();
			case "invalid":
				return SessionViews.invalid("Use an https:// server address.");
			case "preparing":
				return SessionViews.awaiting(null);
			case "finishing":
				return SessionViews.of(SessionView.Phase.FINISHING, SessionView.Outcome.NONE);
			case "signed-out":
				return SessionViews.of(SessionView.Phase.RECONNECT_REQUIRED, SessionView.Outcome.LOGGED_OUT);
			case "protocol":
				return SessionViews.of(SessionView.Phase.UNREACHABLE, SessionView.Outcome.PROTOCOL_FAILED);
			case "approve":
				return SessionViews.awaiting("https://flip.example/api/auth/authorize?response_type=code&client_id=flip-runelite");
			case "connected":
				return SessionViews.bound(SessionView.Phase.CONNECTED, "Op Alpha", PluginIdentity.AccountStatus.ACTIVE,
					DEVICE, null);
			case "device":
				return SessionViews.bound(SessionView.Phase.DEVICE_CHANGED, "Op Alpha",
					PluginIdentity.AccountStatus.ACTIVE, DEVICE, "0b9e5d1c-3f2a-4c7d-8e61-5a4b3c2d1e0f");
			case "paused":
				return SessionViews.bound(SessionView.Phase.PAUSED, "Op Alpha", PluginIdentity.AccountStatus.PENDING,
					DEVICE, null);
			case "reconnect":
				return SessionViews.of(SessionView.Phase.RECONNECT_REQUIRED, SessionView.Outcome.EXPIRED);
			case "resuming":
				return SessionViews.of(SessionView.Phase.RESUMING, SessionView.Outcome.NONE);
			case "unreachable":
				return SessionViews.of(SessionView.Phase.UNREACHABLE, SessionView.Outcome.NONE);
			case "storage":
				return SessionViews.storageFailed(SessionView.Phase.RECONNECT_REQUIRED,
					"The connections folder is not private to you. Delete it, then reconnect.");
			case "connect":
				return SessionViews.of(SessionView.Phase.DISCONNECTED, SessionView.Outcome.NONE);
			default:
				throw new IllegalArgumentException("Unknown session mode " + state);
		}
	}
}
