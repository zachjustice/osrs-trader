package com.qualityflippingalgorithm.fill;

import com.qualityflippingalgorithm.api.ShortlistItem;
import com.google.gson.Gson;
import java.lang.reflect.Proxy;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.atomic.AtomicReference;
import net.runelite.api.Client;
import net.runelite.api.gameval.VarClientID;
import net.runelite.api.widgets.Widget;
import net.runelite.api.widgets.WidgetType;
import net.runelite.client.callback.ClientThread;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

public class GeSearchSuggestionTest
{
	@Test
	public void createsTheSearchSuggestionInTheResultsLayer()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.TEXT);
		results.parent = layer.widget;
		results.relativeX = 10;
		results.relativeY = 20;

		Client client = (Client) Proxy.newProxyInstance(
			getClass().getClassLoader(), new Class<?>[] {Client.class},
			(proxy, method, args) -> {
				if ("getWidget".equals(method.getName()))
				{
					return (Integer) args[0] == 162 && (Integer) args[1] == 53 ? results.widget : null;
				}
				if ("getVarpValue".equals(method.getName()))
				{
					return -1;
				}
				if ("getVarbitValue".equals(method.getName()))
				{
					return 1;
				}
				return defaultValue(method.getReturnType());
			});

		ShortlistItem item = new Gson().fromJson("{\"item_id\":554,\"name\":\"Fire rune\"}", ShortlistItem.class);
		new GeSearchSuggestion(client, new ImmediateClientThread()).show(item);
		new GeSearchSuggestion(client, new ImmediateClientThread()).show(item);

		assertEquals("the current results widget is text, so plugin children belong on its layer", 0, results.createCalls);
		assertEquals(4, layer.dynamicChildren.size());
		assertEquals(124, layer.dynamicChildren.get(0).originalX);
		assertEquals(20, layer.dynamicChildren.get(0).originalY);
		assertClickable(layer.dynamicChildren.get(0), 554);
	}

	@Test
	public void nativeRowIsOverwrittenAndNoOwnRowIsDrawnBesideIt()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;
		for (int i = 0; i < 4; i++)
		{
			results.indexed.put(i, new FakeWidget(i == 0 ? WidgetType.RECTANGLE : i == 3 ? WidgetType.GRAPHIC : WidgetType.TEXT));
		}
		results.indexed.get(1).text = "Previous search:";

		new GeSearchSuggestion(client(results, 12900), new ImmediateClientThread()).show(fireRune());

		assertEquals("Fire rune", results.indexed.get(2).text);
		assertClickable(results.indexed.get(0), 554);
		assertEquals("the native row is reused, so no second row may be created", 0, layer.dynamicChildren.size());
	}

	@Test
	public void ownRowIsOnlyDrawnAfterTheNativeRowNeverAppears()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;

		new GeSearchSuggestion(client(results, 12900), new ImmediateClientThread()).show(fireRune());

		assertEquals(4, layer.dynamicChildren.size());
	}

	@Test
	public void typingHidesEveryOwnWidgetSoNoResultIsCovered()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;
		AtomicReference<String> query = new AtomicReference<>("");
		Client client = client(results, 12900, 1, query);
		GeSearchSuggestion suggestion = new GeSearchSuggestion(client, new ImmediateClientThread());

		suggestion.show(fireRune());
		query.set("fire");
		suggestion.show(fireRune());

		assertEquals(4, layer.dynamicChildren.size());
		for (FakeWidget child : layer.dynamicChildren)
		{
			assertTrue("own widget must not be drawn over the results", child.hidden);
		}
	}

	@Test
	public void typingBeforeAnyOwnRowExistsCreatesNothing()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;

		new GeSearchSuggestion(client(results, -1, 1, new AtomicReference<>("fire")), new ImmediateClientThread())
			.show(fireRune());

		assertEquals(0, layer.dynamicChildren.size());
	}

	@Test
	public void clearingTheQueryRestoresTheSameRowsWithoutDuplicates()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;
		AtomicReference<String> query = new AtomicReference<>("");
		GeSearchSuggestion suggestion = new GeSearchSuggestion(
			client(results, 12900, 1, query), new ImmediateClientThread());

		suggestion.show(fireRune());
		query.set("fire");
		suggestion.show(waterRune());
		assertEquals("fire", query.get());
		assertTrue(layer.dynamicChildren.stream().allMatch(child -> child.hidden));
		query.set("");
		suggestion.show(waterRune());

		assertClickable(layer.dynamicChildren.get(0), 555);
		assertEquals("the hidden rows are reused, not stacked", 4, layer.dynamicChildren.size());
		for (FakeWidget child : layer.dynamicChildren)
		{
			assertFalse(child.hidden);
		}
	}

	@Test
	public void nativeResultsAreNotOverwrittenWhileTyping()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;
		for (int i = 0; i < 4; i++)
		{
			results.indexed.put(i, new FakeWidget(WidgetType.TEXT));
			results.indexed.get(i).text = "Result " + i;
		}

		new GeSearchSuggestion(client(results, 12900, 0, new AtomicReference<>("fire")), new ImmediateClientThread())
			.show(fireRune());

		assertEquals("Result 1", results.indexed.get(1).text);
		assertEquals("Result 2", results.indexed.get(2).text);
		assertEquals(0, layer.dynamicChildren.size());
	}

	@Test
	public void hidingTheSearchResultsHidesTheSiblingSuggestion()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.TEXT);
		results.parent = layer.widget;
		GeSearchSuggestion suggestion = new GeSearchSuggestion(
			client(results, -1, 1, new AtomicReference<>("")), new ImmediateClientThread());
		suggestion.show(fireRune());
		results.hidden = true;
		suggestion.show(waterRune());

		for (FakeWidget child : layer.dynamicChildren) assertTrue(child.hidden);
	}

	@Test
	public void gameHiddenNativeRowIsNotMadeVisibleOrReplaced()
	{
		FakeWidget results = nativeResults();
		results.indexed.get(0).hidden = true;
		results.indexed.get(1).text = "Previous search:";
		GeSearchSuggestion suggestion = new GeSearchSuggestion(
			client(results, 12900), new ImmediateClientThread());
		suggestion.show(fireRune());

		assertTrue(results.indexed.get(0).hidden);
		assertEquals("Previous search:", results.indexed.get(1).text);
	}

	@Test
	public void clearHidesPluginOwnedSuggestion()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.TEXT);
		results.parent = layer.widget;
		GeSearchSuggestion suggestion = new GeSearchSuggestion(
			client(results, -1, 1, new AtomicReference<>("")), new ImmediateClientThread());
		suggestion.show(fireRune());
		suggestion.clear();
		for (FakeWidget child : layer.dynamicChildren) assertTrue(child.hidden);
	}

	@Test
	public void clearHidesRewrittenNativeSuggestion()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;
		for (int i = 0; i < 4; i++)
		{
			results.indexed.put(i, new FakeWidget(WidgetType.TEXT));
		}
		GeSearchSuggestion suggestion = new GeSearchSuggestion(
			client(results, 12900, 0, new AtomicReference<>("")), new ImmediateClientThread());
		suggestion.show(fireRune());
		suggestion.clear();
		for (FakeWidget child : results.indexed.values()) assertTrue(child.hidden);
	}

	@Test
	public void aPartiallyGameHiddenNativeSuggestionCannotRetainTheOldCandidate()
	{
		FakeWidget results = nativeResults();
		GeSearchSuggestion suggestion = new GeSearchSuggestion(
			client(results, 12900), new ImmediateClientThread());
		suggestion.show(fireRune());
		results.indexed.get(3).hidden = true;
		suggestion.show(waterRune());

		for (FakeWidget child : results.indexed.values()) assertTrue(child.hidden);
		suggestion.show(waterRune());
		for (FakeWidget child : results.indexed.values()) assertTrue(child.hidden);

		// The game reveals its icon without rebuilding the row.
		results.indexed.get(3).hidden = false;
		suggestion.show(waterRune());

		for (FakeWidget child : results.indexed.values()) assertFalse(child.hidden);
		assertEquals("Water rune", results.indexed.get(2).text);
		assertClickable(results.indexed.get(0), 555);
	}

	@Test
	public void aNewCandidateReplacesAClearedNativeSuggestion()
	{
		FakeWidget results = nativeResults();
		GeSearchSuggestion suggestion = new GeSearchSuggestion(
			client(results, 12900), new ImmediateClientThread());
		suggestion.show(fireRune());
		suggestion.clear();
		suggestion.show(waterRune());

		assertEquals("Water rune", results.indexed.get(2).text);
		assertClickable(results.indexed.get(0), 555);
	}

	@Test
	public void typingHidesARewrittenNativeRowUntilTheGameRebuildsResults()
	{
		FakeWidget results = nativeResults();
		AtomicReference<String> query = new AtomicReference<>("");
		GeSearchSuggestion suggestion = new GeSearchSuggestion(
			client(results, 12900, 0, query), new ImmediateClientThread());
		suggestion.show(fireRune());
		query.set("water");
		suggestion.show(fireRune());
		for (FakeWidget child : results.indexed.values()) assertTrue(child.hidden);

		// The game rebuilds the row as a real result, which remains visible.
		for (FakeWidget child : results.indexed.values())
		{
			child.hidden = false;
			child.text = "Water rune";
			child.name = "Water rune";
		}
		suggestion.show(fireRune());
		for (FakeWidget child : results.indexed.values()) assertFalse(child.hidden);
	}

	@Test
	public void clearLeavesNativeSearchResultsVisibleAfterTyping()
	{
		FakeWidget results = nativeResults();
		AtomicReference<String> query = new AtomicReference<>("");
		GeSearchSuggestion suggestion = new GeSearchSuggestion(
			client(results, 12900, 0, query), new ImmediateClientThread());
		suggestion.show(fireRune());
		query.set("fire");
		for (int i = 0; i < 4; i++)
		{
			results.indexed.get(i).name = "Result " + i;
			results.indexed.get(i).text = "Result " + i;
		}

		suggestion.clear();

		for (FakeWidget child : results.indexed.values())
		{
			assertFalse("typing replaces the suggestion with native results", child.hidden);
		}
	}

	@Test
	public void clearLeavesNativeRowVisibleWhenSuggestionWasReplaced()
	{
		FakeWidget results = nativeResults();
		GeSearchSuggestion suggestion = new GeSearchSuggestion(
			client(results, 12900), new ImmediateClientThread());
		suggestion.show(fireRune());
		results.indexed.get(0).name = "<col=ff9040>Water rune</col>";
		results.indexed.get(1).text = "Previous search:";

		suggestion.clear();

		for (FakeWidget child : results.indexed.values())
		{
			assertFalse("the native row replaced the plugin suggestion", child.hidden);
		}
	}

	@Test
	public void clearLeavesNativeRowVisibleAfterSearchScreenReopens()
	{
		AtomicReference<FakeWidget> currentResults = new AtomicReference<>(nativeResults());
		GeSearchSuggestion suggestion = new GeSearchSuggestion(
			client(currentResults, 12900, 0, new AtomicReference<>("")), new ImmediateClientThread());
		suggestion.show(fireRune());
		currentResults.set(null);
		suggestion.show(fireRune());
		FakeWidget reopened = nativeResults();
		reopened.indexed.get(1).text = "Previous search:";
		currentResults.set(reopened);

		suggestion.clear();

		for (FakeWidget child : reopened.indexed.values())
		{
			assertFalse("the reopened screen has its own native row", child.hidden);
		}
	}

	@Test
	public void delayedAttemptForAnEarlierItemCannotRepaintTheNativeRow()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;
		QueuedClientThread clientThread = new QueuedClientThread();
		GeSearchSuggestion suggestion = new GeSearchSuggestion(client(results, 12900), clientThread);

		suggestion.show(fireRune());
		clientThread.runNext();
		suggestion.show(waterRune());
		clientThread.runNext();
		for (int i = 0; i < 4; i++)
		{
			results.indexed.put(i, new FakeWidget(WidgetType.TEXT));
		}
		clientThread.runAll();

		assertEquals("Water rune", results.indexed.get(2).text);
		assertEquals(0, layer.dynamicChildren.size());
	}

	@Test
	public void delayedAttemptForAnEarlierItemCannotRepaintTheFallbackRow()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;
		QueuedClientThread clientThread = new QueuedClientThread();
		GeSearchSuggestion suggestion = new GeSearchSuggestion(client(results, 12900), clientThread);

		suggestion.show(fireRune());
		clientThread.runNext();
		suggestion.show(waterRune());
		clientThread.runAll();

		assertEquals(4, layer.dynamicChildren.size());
		assertEquals("Water rune", layer.dynamicChildren.get(2).text);
	}

	@Test
	public void clearWithPendingAttemptsRestoresTheNativeSearch()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;
		QueuedClientThread clientThread = new QueuedClientThread();
		GeSearchSuggestion suggestion = new GeSearchSuggestion(client(results, 12900), clientThread);

		suggestion.show(fireRune());
		clientThread.runNext();
		suggestion.show(waterRune());
		clientThread.runNext();
		suggestion.clear();
		for (int i = 0; i < 4; i++)
		{
			results.indexed.put(i, new FakeWidget(WidgetType.TEXT));
		}
		results.indexed.get(1).text = "Previous search:";
		clientThread.runAll();

		assertEquals("Previous search:", results.indexed.get(1).text);
		assertEquals(0, layer.dynamicChildren.size());
	}

	private static void assertClickable(FakeWidget row, int itemId)
	{
		assertEquals("Select", row.actions[0]);
		assertArrayEquals(new Object[] {754, itemId, 84}, row.onOp);
		assertNull(row.onKey);
		assertFalse(row.hidden);
	}

	private static FakeWidget nativeResults()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;
		for (int i = 0; i < 4; i++)
		{
			results.indexed.put(i, new FakeWidget(WidgetType.TEXT));
		}
		return results;
	}

	private static ShortlistItem fireRune()
	{
		return new Gson().fromJson("{\"item_id\":554,\"name\":\"Fire rune\"}", ShortlistItem.class);
	}

	private static ShortlistItem waterRune()
	{
		return new Gson().fromJson("{\"item_id\":555,\"name\":\"Water rune\"}", ShortlistItem.class);
	}

	private static Client client(FakeWidget results, int lastSearchItem)
	{
		return client(results, lastSearchItem, 0, new AtomicReference<>(""));
	}

	private static Client client(FakeWidget results, int lastSearchItem, int showLastSearchVarbit, AtomicReference<String> query)
	{
		return client(new AtomicReference<>(results), lastSearchItem, showLastSearchVarbit, query);
	}

	private static Client client(AtomicReference<FakeWidget> results, int lastSearchItem, int showLastSearchVarbit,
		AtomicReference<String> query)
	{
		return (Client) Proxy.newProxyInstance(
			GeSearchSuggestionTest.class.getClassLoader(), new Class<?>[] {Client.class},
			(proxy, method, args) -> {
				switch (method.getName())
				{
					case "getWidget": return (Integer) args[0] == 162 && (Integer) args[1] == 53
						&& results.get() != null ? results.get().widget : null;
					case "getVarpValue": return lastSearchItem;
					case "getVarbitValue": return showLastSearchVarbit;
					case "getVarcStrValue": return (Integer) args[0] == VarClientID.MESLAYERINPUT ? query.get() : "";
					case "menuAction": throw new AssertionError("GE action dispatched by plugin");
					default: return defaultValue(method.getReturnType());
				}
			});
	}

	private static final class ImmediateClientThread extends ClientThread
	{
		@Override
		public void invokeLater(Runnable runnable)
		{
			runnable.run();
		}
	}

	/** Runs queued work only when the test advances it, like game ticks. */
	private static final class QueuedClientThread extends ClientThread
	{
		private final java.util.ArrayDeque<Runnable> queue = new java.util.ArrayDeque<>();

		@Override
		public void invokeLater(Runnable runnable)
		{
			queue.add(runnable);
		}

		private void runNext()
		{
			queue.remove().run();
		}

		private void runAll()
		{
			while (!queue.isEmpty())
			{
				runNext();
			}
		}
	}

	private static final class FakeWidget
	{
		private final Widget widget;
		private final int type;
		private final List<FakeWidget> dynamicChildren = new ArrayList<>();
		private Widget parent;
		private int relativeX;
		private int relativeY;
		private int originalX;
		private int originalY;
		private int createCalls;
		private boolean hidden;
		private String[] actions;
		private Object[] onOp;
		private Object[] onKey;
		private String name;
		private String text = "";
		private final java.util.Map<Integer, FakeWidget> indexed = new java.util.HashMap<>();

		private FakeWidget(int type)
		{
			this.type = type;
			widget = (Widget) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] {Widget.class},
				(proxy, method, args) -> invoke(method.getName(), method.getReturnType(), args));
		}

		private Object invoke(String methodName, Class<?> returnType, Object[] args)
		{
			switch (methodName)
			{
				case "getType": return type;
				case "getParent": return parent;
				case "isHidden":
				case "isSelfHidden": return hidden;
				case "getRelativeX": return relativeX;
				case "getRelativeY": return relativeY;
				case "getDynamicChildren": return dynamicChildren.stream().map(child -> child.widget).toArray(Widget[]::new);
				case "getName": return this.name;
				case "getText": return text;
				case "getChild": return indexed.containsKey((Integer) args[0]) ? indexed.get((Integer) args[0]).widget : null;
				case "setText": this.text = (String) args[0]; return widget;
				case "createChild":
					createCalls++;
					if (type != WidgetType.LAYER)
					{
						throw new UnsupportedOperationException("children can only be created on type layer widgets");
					}
					FakeWidget child = new FakeWidget((Integer) args[1]);
					child.parent = widget;
					dynamicChildren.add(child);
					return child.widget;
				case "setOriginalX": originalX = (Integer) args[0]; return widget;
				case "setOriginalY": originalY = (Integer) args[0]; return widget;
				case "setName": this.name = (String) args[0]; return widget;
				case "setFontId":
				case "setOriginalWidth":
				case "setOriginalHeight":
				case "setYTextAlignment":
				case "setItemId":
				case "setItemQuantity":
				case "setItemQuantityMode":
				case "setRotationX":
				case "setModelZoom":
				case "setBorderType":
				case "setTextColor":
				case "setOpacity":
				case "setFilled":
				case "setHasListener": return widget;
				case "setOnOpListener": onOp = (Object[]) args[0]; return widget;
				case "setOnKeyListener": onKey = (Object[]) args[0]; return widget;
				case "setOnMouseOverListener":
				case "setOnMouseLeaveListener": return widget;
				case "getActions": return actions;
				case "setAction":
					if (actions == null)
					{
						actions = new String[10];
					}
					actions[(Integer) args[0]] = (String) args[1];
					return widget;
				case "setHidden": hidden = (Boolean) args[0]; return widget;
				case "revalidate": return null;
				default: return defaultValue(returnType);
			}
		}
	}

	private static Object defaultValue(Class<?> type)
	{
		if (type == boolean.class)
		{
			return false;
		}
		if (type.isPrimitive())
		{
			return 0;
		}
		return null;
	}
}
