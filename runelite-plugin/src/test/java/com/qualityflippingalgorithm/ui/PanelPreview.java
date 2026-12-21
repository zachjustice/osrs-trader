package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.FlipStats;
import com.qualityflippingalgorithm.api.ShortlistItem;
import com.qualityflippingalgorithm.auth.PluginIdentity;
import com.qualityflippingalgorithm.auth.SessionView;
import com.qualityflippingalgorithm.auth.SessionViews;
import com.google.gson.Gson;
import java.awt.Component;
import java.awt.Container;
import java.awt.Graphics2D;
import java.awt.image.BufferedImage;
import java.io.File;
import javax.imageio.ImageIO;
import javax.swing.JFrame;

/** Dev-only: paints the Sidebar to a PNG so its layout can be eyeballed without a client. */
public class PanelPreview
{
	private static final int WIDTH = 242;
	private static final int HEIGHT = 600;

	public static void main(String[] args) throws Exception
	{
		Gson gson = new Gson();
		ShortlistItem item = gson.fromJson("{\"item_id\":561,\"name\":\"Nature rune\",\"buy\":158,\"sell\":167,"
			+ "\"qty\":1232,\"net_unit\":7.2,\"e_profit\":8640,\"score\":21400,\"insta_buy\":167,"
			+ "\"insta_sell\":156,\"last_buy_price\":155,\"last_sell_price\":null,"
			+ "\"full_qty\":4800,\"remaining_buy_limit\":16768}", ShortlistItem.class);

		com.qualityflippingalgorithm.api.ItemQuote quote = gson.fromJson("{\"item_id\":1965,\"name\":\"Cabbage\","
			+ "\"buy\":2,\"sell\":4,\"qty\":11000,\"net_unit\":1.8,\"e_profit\":19800,\"score\":4100,"
			+ "\"rejected\":\"volume concentration\",\"insta_buy\":4,\"insta_sell\":2,"
			+ "\"last_buy_price\":3,\"last_sell_price\":5,"
			+ "\"full_qty\":11000,\"remaining_buy_limit\":25000}", com.qualityflippingalgorithm.api.ItemQuote.class);

		// No fitted plan at all (buy/sell/qty/net_unit/e_profit/score all null)
		// -- exercises the "unprofitable/no-history item still shows insta
		// prices and the rejection reason" path in showViewingQuote.
		com.qualityflippingalgorithm.api.ItemQuote unpricedQuote = gson.fromJson("{\"item_id\":1953,\"name\":\"Cabbage seed\","
			+ "\"buy\":null,\"sell\":null,\"qty\":null,\"net_unit\":null,\"e_profit\":null,\"score\":null,"
			+ "\"rejected\":\"coverage\",\"insta_buy\":6,\"insta_sell\":3,"
			+ "\"last_buy_price\":null,\"last_sell_price\":null,"
			+ "\"full_qty\":null,\"remaining_buy_limit\":9000}", com.qualityflippingalgorithm.api.ItemQuote.class);

		com.qualityflippingalgorithm.api.TaxConfigCache taxConfigCache = new com.qualityflippingalgorithm.api.TaxConfigCache();
		taxConfigCache.set(new com.qualityflippingalgorithm.api.TaxConfig(0.02d, 5_000_000L, 50,
			java.util.Collections.emptyList()));

		// Two lots an hour apart, so the "stats" mode exercises a range that
		// holds some of the log rather than all of it.
		long now = System.currentTimeMillis();
		FlipStats stats = gson.fromJson("{\"items\":[{\"lots\":["
			+ "{\"sell_completed_at_ms\":" + (now - 600_000L) + ",\"profit\":8640,\"buy_cost\":194600},"
			+ "{\"sell_completed_at_ms\":" + (now - 7_200_000L) + ",\"profit\":-1200,\"buy_cost\":80000}"
			+ "]}]}", FlipStats.class);

		QfaPanel panel = new QfaPanel(() -> {}, () -> {}, window -> {}, tier -> {}, () -> {}, null, taxConfigCache,
			itemId -> 155L);
		panel.setHotkeys("Tab", "E");
		String mode = args.length > 1 ? args[1] : "candidate";
		panel.showStats(StatsWindow.H24, StatsLedger.of(stats).slice(0L));
		if ("quote".equals(mode))
		{
			panel.showViewingQuote(quote);
		}
		else if ("quote-unpriced".equals(mode))
		{
			panel.showViewingQuote(unpricedQuote);
		}
		else if ("empty".equals(mode))
		{
			panel.showNoCandidates();
			// Nothing to trade and nothing traded: the card's own empty state,
			// which must read as "no flip closed", not as "you made 0 gp".
			panel.showStats(StatsWindow.SESSION, StatsLedger.empty().slice(0L));
		}
		else if ("slots-filled".equals(mode))
		{
			panel.showAllSlotsFilled();
		}
		else if ("offline".equals(mode))
		{
			panel.showPersonalUnreachable();
		}
		else if ("offline-session".equals(mode))
		{
			// A Plugin session's Offline notice over the last good card.
			panel.showCandidate(item);
			panel.showPersonalUnreachable();
		}
		else if ("not-connected".equals(mode))
		{
			panel.showSession(sessionView("reconnect"));
			panel.showNotConnected();
		}
		else if ("exhausted-sell".equals(mode))
		{
			// The Free allowance is spent and counted buys still need a sell.
			panel.showSellGuidance(java.util.List.of(
				new Gson().fromJson("{\"item_id\":555,\"name\":\"Water rune\",\"units\":12000,\"active_buy_offers\":0,\"sell\":7}",
					com.qualityflippingalgorithm.api.SellGuidance.class),
				new Gson().fromJson("{\"item_id\":561,\"name\":\"Nature rune\",\"units\":0,\"active_buy_offers\":1,\"sell\":null}",
					com.qualityflippingalgorithm.api.SellGuidance.class)));
		}
		else if ("exhausted-upgrade".equals(mode))
		{
			panel.showAccessGuide(AccessGuide.exhausted(now + 5 * 60 * 60 * 1000L, null));
		}
		else if ("access-inactive".equals(mode))
		{
			// Every purchased slot holds another Character.
			panel.showSession(sessionView("connected"));
			panel.showAccessGuide(AccessGuide.inactive(previewAccess("inactive", "no_capacity", "null")));
		}
		else if ("billing-grace".equals(mode))
		{
			// A failed renewal keeps paid advice until its deadline.
			panel.showSession(sessionView("connected"));
			panel.showBillingNotice(AccessGuide.notice(previewAccess("paid", null,
				"{\"kind\":\"renewal_grace\",\"deadline_ms\":" + (now + 6L * 24 * 60 * 60 * 1000) + "}")));
			panel.showCandidate(item);
		}
		else if ("decision-refused".equals(mode))
		{
			panel.showCandidate(item);
			panel.showDecisionNotice("The server refused this choice.");
		}
		else if ("unresolved".equals(mode))
		{
			// Acknowledged evidence the server kept without counting it.
			panel.showSession(sessionView("connected"));
			panel.showUnresolvedEvidence(2);
			panel.showCandidate(item);
		}
		else if ("stats".equals(mode))
		{
			panel.showCandidate(item);
			panel.showStats(StatsWindow.H1,
				StatsLedger.of(stats).slice(StatsWindow.H1.startMs(now, now)));
		}
		else if ("stale".equals(mode))
		{
			// The "STALE" badge next to the eyebrow, shown once the last
			// response's generated_at is more than
			// QfaPlugin.STALE_AFTER_SECONDS old -- the numbers
			// themselves are untouched.
			panel.showCandidate(item);
			panel.setStale(true);
		}
		else if (mode.startsWith("session-"))
		{
			// The Plugin-session card above the trade card, one state per mode:
			// session-connect, session-approve, session-connected,
			// session-device, session-paused, session-reconnect,
			// session-resuming, session-unreachable, session-storage.
			panel.showCandidate(item);
			panel.showSession(sessionView(mode.substring("session-".length())));
		}
		else if ("candidate-dropped".equals(mode))
		{
			// The pinned candidate has dropped out of the live
			// response (a filter it now fails) -- the card stays up, priced
			// from an on-demand quote instead, with the rejection reason
			// shown as the caveat.
			panel.showCandidateFromQuote(quote);
		}
		else
		{
			panel.showCandidate(item);
		}

		JFrame frame = new JFrame();
		frame.add(panel.getWrappedPanel());
		frame.setSize(WIDTH, HEIGHT);
		Container content = frame.getContentPane();
		content.setSize(WIDTH, HEIGHT);
		layoutDeep(content);

		BufferedImage image = new BufferedImage(WIDTH, HEIGHT, BufferedImage.TYPE_INT_ARGB);
		Graphics2D g = image.createGraphics();
		content.printAll(g);
		g.dispose();
		ImageIO.write(image, "png", new File(args[0]));
		System.out.println("wrote " + args[0]);
		System.exit(0);
	}

	private static SessionView sessionView(String state)
	{
		String device = "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55";
		switch (state)
		{
			case "approve":
				return SessionViews.awaiting("https://flip.example/api/auth/authorize?response_type=code&client_id=flip-runelite");
			case "connected":
				return SessionViews.bound(SessionView.Phase.CONNECTED, "Op Alpha", PluginIdentity.AccountStatus.ACTIVE,
					device, null);
			case "device":
				return SessionViews.bound(SessionView.Phase.DEVICE_CHANGED, "Op Alpha",
					PluginIdentity.AccountStatus.ACTIVE, device, "0b9e5d1c-3f2a-4c7d-8e61-5a4b3c2d1e0f");
			case "paused":
				return SessionViews.bound(SessionView.Phase.PAUSED, "Op Alpha", PluginIdentity.AccountStatus.PENDING,
					device, null);
			case "reconnect":
				return SessionViews.of(SessionView.Phase.RECONNECT_REQUIRED, SessionView.Outcome.EXPIRED);
			case "resuming":
				return SessionViews.of(SessionView.Phase.RESUMING, SessionView.Outcome.NONE);
			case "unreachable":
				return SessionViews.of(SessionView.Phase.UNREACHABLE, SessionView.Outcome.NONE);
			case "storage":
				return SessionViews.storageFailed(SessionView.Phase.RECONNECT_REQUIRED,
					"The connections folder is not private to you. Delete it, then reconnect.");
			default:
				return SessionViews.of(SessionView.Phase.DISCONNECTED, SessionView.Outcome.DENIED);
		}
	}

	private static void layoutDeep(Component c)
	{
		if (c instanceof Container)
		{
			Container container = (Container) c;
			container.doLayout();
			for (Component child : container.getComponents())
			{
				layoutDeep(child);
			}
		}
	}

	private static com.qualityflippingalgorithm.api.CharacterAccess previewAccess(String state, String reason, String notice)
	{
		return new Gson().fromJson("{\"character_id\":\"preview\",\"display_label\":\"Alt\",\"access\":\"active\","
			+ "\"slot_capacity\":3,\"access_decision\":{\"state\":\"" + state + "\",\"reason\":"
			+ (reason == null ? "null" : "\"" + reason + "\"") + ",\"reassignment_deadline_ms\":null},"
			+ "\"billing_notice\":" + notice + ",\"allowance\":null}",
			com.qualityflippingalgorithm.api.CharacterDetection.Character.class).currentAccess();
	}
}
