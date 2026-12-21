package com.flipcopilot.fill;

import com.flipcopilot.api.ShortlistItem;
import java.util.concurrent.atomic.AtomicLong;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.Client;
import net.runelite.api.gameval.VarClientID;
import net.runelite.api.widgets.JavaScriptCallback;
import net.runelite.api.widgets.Widget;
import net.runelite.api.widgets.WidgetType;
import net.runelite.client.callback.ClientThread;

/**
 * Pre-populates the Item Search screen's "last search" search-suggestion row
 * with the plugin's current candidate, instead of leaving whatever the
 * player actually last searched for. The row itself is a native client
 * feature (search for an item once, and it appears as a one-click shortcut
 * next time) -- this class repoints that same row at our own candidate.
 *
 * There is no RuneLite widget-ID constant for any of this; every id and
 * script param below comes from decompiling the installed Flipping Copilot
 * plugin's own GePreviousSearch class
 * (~/.runelite/plugins/flipping-copilot*.jar), the only reference
 * implementation found for driving this row.
 *
 * The native search-results widget (162, 53; it was 162, 52 before a client update moved it, which is why a stale id left the native row visible underneath our own) reserves index 0-3 for the row:
 * a clickable sprite (0, the row itself), a static label (1), the item name
 * (2), and the item's 3D icon (3). Whether those four widgets already exist
 * depends on native state this class doesn't control:
 *   - varp 2674 (last item id the player actually searched, -1 if never) --
 *     if set, the client's own script already built the row this tick, so
 *     it must be overwritten in place ({@link Widget#getChild}), not
 *     recreated.
 *   - varbit 10295 ("remember last GE search" client setting, 0 = on) -- if
 *     the player has turned this off, the client never builds the row at
 *     all regardless of varp 2674, so it must always be created fresh
 *     ({@link Widget#createChild}). The current client makes that widget a
 *     text widget, so plugin-created children instead belong to its layer
 *     parent, with their positions translated into that parent's coordinates.
 * Plugin-created widgets have private names, so repeated calls while the
 * search screen stays open (e.g. one per Skip) update the same row instead
 * of stacking duplicates.
 *
 * Our row lives in the results widget's layer parent, which the client draws
 * above the results widget's own children -- so once the player types, the
 * client fills the results widget with real search results and our row would
 * sit on top of the first of them and take its clicks. The native row has no
 * such problem (the client rebuilds the results over it). The row is therefore
 * only visible while the search box is empty: the typed text is the string
 * varc {@link VarClientID#MESLAYERINPUT}, and while it is non-empty every
 * plugin-created widget is hidden. A still-rewritten native row is also
 * hidden until the client replaces it with real results. Clearing the box
 * repaints the candidate, reusing the hidden plugin widgets or the native
 * row. Native widgets hidden by the game stay hidden.
 */
@Singleton
public class GeSearchSuggestion
{
	private static final int SEARCH_GROUP = 162;
	private static final int SEARCH_RESULTS_CHILD = 53;

	private static final int VARP_LAST_SEARCH_ITEM = 2674;
	private static final int VARBIT_SHOW_LAST_SEARCH = 10295;

	// Widget types passed to createChild -- 3 (clickable sprite/box), 4
	// (text), 5 (item/model icon). Copied verbatim from the decompile;
	// RuneLite's WidgetType enum wasn't trusted here since this if3 layer's
	// exact type semantics weren't independently confirmed.
	private static final int WIDGET_TYPE_ROW = 3;
	private static final int WIDGET_TYPE_TEXT = 4;
	private static final int WIDGET_TYPE_ICON = 5;

	// Native search row click script and parameters.
	private static final int SCRIPT_SELECT_SEARCH_ITEM = 754;
	private static final int OP_SELECT = 84;

	private static final String NAME_COLOR_PREFIX = "<col=ff9040>";
	private static final String NAME_COLOR_SUFFIX = "</col>";
	private static final String LABEL_TEXT = "Suggested item:";
	private static final String SELECT_OPTION = "Select";
	private static final String OWN_PREFIX = "Flip Copilot search suggestion";
	// Game ticks to wait for the native row before drawing our own.
	private static final int NATIVE_ROW_WAIT_ATTEMPTS = 10;
	private static final String OWN_ROW_NAME = "Flip Copilot search suggestion row";
	private static final String OWN_LABEL_NAME = "Flip Copilot search suggestion label";
	private static final String OWN_ITEM_NAME = "Flip Copilot search suggestion item";
	private static final String OWN_ICON_NAME = "Flip Copilot search suggestion icon";

	private final Client client;
	private final ClientThread clientThread;
	// Each show and clear takes a new version; a queued attempt paints only
	// while its version is still current, so a retry for an earlier item
	// cannot take the row or fallback from a later one.
	private final AtomicLong version = new AtomicLong();
	private Widget lastLayer;
	private NativeRow rewritten;

	private static final class NativeRow
	{
		final Widget results;
		final Widget row;
		final String name;
		// Only a row we hid ourselves can be shown again.
		boolean suppressed;

		NativeRow(Widget results, Widget row)
		{
			this.results = results;
			this.row = row;
			this.name = row.getName();
		}
	}

	@Inject
	public GeSearchSuggestion(Client client, ClientThread clientThread)
	{
		this.client = client;
		this.clientThread = clientThread;
	}

	/**
	 * Shows `item` as the Item Search screen's search-suggestion row. No-op if
	 * that screen isn't currently open. A later show or {@link #clear}
	 * supersedes any attempt still waiting for the native row. Safe to call
	 * from any thread.
	 */
	public void show(ShortlistItem item)
	{
		show(item.getItemId(), item.getName(), 0, version.incrementAndGet());
	}

	/** Removes an Account's suggestion, including a native row we repointed at it. */
	public void clear()
	{
		long expectedVersion = version.incrementAndGet();
		clientThread.invokeLater(() -> {
			if (expectedVersion != version.get())
			{
				return;
			}
			hideOwnWidgets(lastLayer);
			Widget results = client.getWidget(SEARCH_GROUP, SEARCH_RESULTS_CHILD);
			forgetIfWidgetChanged(results);
			if (results != null)
			{
				hideOwnWidgets(suggestionLayer(results));
				hideRewrittenRow(results);
			}
			lastLayer = null;
		});
	}

	private void hideRewrittenRow(Widget results)
	{
		if (stillRewritten(results))
		{
			boolean allVisible = true;
			boolean allHidden = true;
			for (int i = 0; i < 4; i++)
			{
				Widget child = results.getChild(i);
				allVisible &= child != null && !child.isSelfHidden();
				allHidden &= child != null && child.isSelfHidden();
			}
			rewritten.suppressed = allVisible || (rewritten.suppressed && allHidden);
			for (int i = 0; i < 4; i++)
			{
				Widget child = results.getChild(i);
				if (child != null)
				{
					child.setHidden(true);
					child.revalidate();
				}
			}
		}
	}

	private void show(int itemId, String name, int attempt, long expectedVersion)
	{
		clientThread.invokeLater(() -> {
			if (expectedVersion != version.get())
			{
				return;
			}
			Widget searchResults = client.getWidget(SEARCH_GROUP, SEARCH_RESULTS_CHILD);
			forgetIfWidgetChanged(searchResults);
			Widget layer = searchResults != null ? suggestionLayer(searchResults) : null;
			if (lastLayer != layer)
			{
				hideOwnWidgets(lastLayer);
				lastLayer = layer;
			}
			if (searchResults == null)
			{
				return;
			}
			if (searchResults.isHidden() || isSearching())
			{
				hideRewrittenRow(searchResults);
				hideOwnWidgets(layer);
				return;
			}
			boolean nativeRowExpected = client.getVarpValue(VARP_LAST_SEARCH_ITEM) != -1
				&& client.getVarbitValue(VARBIT_SHOW_LAST_SEARCH) == 0;
			if (nativeRowExpected)
			{
				if (updateNativeRow(searchResults, itemId, name))
				{
					// Our own row, if an earlier call had to create one, would
					// otherwise stay drawn on top of the native row.
					hideOwnWidgets(layer);
					return;
				}
				if (attempt < NATIVE_ROW_WAIT_ATTEMPTS)
				{
					// This runs the moment the chatbox state flips, before the
					// client's own script has built the native row; creating
					// our own row now would leave a duplicate once it does.
					show(itemId, name, attempt + 1, expectedVersion);
					return;
				}
			}
			if (layer == null)
			{
				return;
			}
			hideRewrittenRow(searchResults);
			Widget row = findOwnWidget(layer, OWN_ROW_NAME);
			if (row != null)
			{
				updateOwnRow(layer, searchResults, row, itemId, name);
				return;
			}
			createRow(layer, searchResults, itemId, name);
		});
	}

	/** True once the player has typed a query, i.e. the results widget holds real search results. */
	private boolean isSearching()
	{
		String query = client.getVarcStrValue(VarClientID.MESLAYERINPUT);
		return query != null && !query.isEmpty();
	}

	private static void hideOwnWidgets(@Nullable Widget layer)
	{
		Widget[] children = layer != null ? layer.getDynamicChildren() : null;
		if (children == null)
		{
			return;
		}
		for (Widget child : children)
		{
			String name = child != null ? child.getName() : null;
			if (name != null && name.startsWith(OWN_PREFIX) && !child.isSelfHidden())
			{
				child.setHidden(true);
				child.revalidate();
			}
		}
	}

	@Nullable
	private static Widget suggestionLayer(Widget searchResults)
	{
		Widget parent = searchResults.getParent();
		return parent != null && parent.getType() == WidgetType.LAYER ? parent : null;
	}

	private void forgetIfWidgetChanged(@Nullable Widget results)
	{
		if (results == null || !stillRewritten(results))
		{
			forgetNativeRow();
		}
	}

	private void forgetNativeRow()
	{
		rewritten = null;
	}

	private boolean stillRewritten(Widget results)
	{
		Widget row = results.getChild(0);
		Widget label = results.getChild(1);
		return rewritten != null && results == rewritten.results && row == rewritten.row
			&& rewritten.name.equals(row.getName()) && label != null && LABEL_TEXT.equals(label.getText());
	}

	/** Overwrites a native row in place. Returns false when the client has not built all of its children yet. */
	private boolean updateNativeRow(Widget searchResults, int itemId, String name)
	{
		Widget row = searchResults.getChild(0);
		Widget label = searchResults.getChild(1);
		Widget itemName = searchResults.getChild(2);
		Widget icon = searchResults.getChild(3);
		if (row == null || label == null || itemName == null || icon == null)
		{
			return false;
		}
		if (row.isHidden() || label.isHidden() || itemName.isHidden() || icon.isHidden())
		{
			if (!stillRewritten(searchResults) || !rewritten.suppressed
				|| !row.isSelfHidden() || !label.isSelfHidden() || !itemName.isSelfHidden() || !icon.isSelfHidden())
			{
				hideRewrittenRow(searchResults);
				return true;
			}
			row.setHidden(false);
			label.setHidden(false);
			itemName.setHidden(false);
			icon.setHidden(false);
		}
		label.setText(LABEL_TEXT);
		label.revalidate();
		configureRow(row, itemId, name, 114, 0);
		// Native rows use their name as the hover text, while our layer row's
		// name also carries a private identity so it can be reused later.
		row.setName(NAME_COLOR_PREFIX + name + NAME_COLOR_SUFFIX);
		rewritten = new NativeRow(searchResults, row);
		itemName.setText(name);
		itemName.revalidate();
		icon.setItemId(itemId);
		icon.revalidate();
		return true;
	}

	private void updateOwnRow(Widget layer, Widget searchResults, Widget row, int itemId, String name)
	{
		configureRow(row, itemId, name, searchResults.getRelativeX() + 114, searchResults.getRelativeY());
		Widget label = findOwnWidget(layer, OWN_LABEL_NAME);
		if (label != null)
		{
			label.setHidden(false);
			label.revalidate();
		}
		row.setHidden(false);
		Widget itemName = findOwnWidget(layer, OWN_ITEM_NAME);
		if (itemName != null)
		{
			itemName.setText(name);
			itemName.setHidden(false);
			itemName.revalidate();
		}
		Widget icon = findOwnWidget(layer, OWN_ICON_NAME);
		if (icon != null)
		{
			icon.setItemId(itemId);
			icon.setHidden(false);
			icon.revalidate();
		}
	}

	private void createRow(Widget layer, Widget searchResults, int itemId, String name)
	{
		Widget row = layer.createChild(-1, WIDGET_TYPE_ROW);
		row.setName(OWN_ROW_NAME);
		configureRow(row, itemId, name, searchResults.getRelativeX() + 114, searchResults.getRelativeY());

		Widget label = layer.createChild(-1, WIDGET_TYPE_TEXT);
		label.setName(OWN_LABEL_NAME);
		label.setText(LABEL_TEXT);
		label.setFontId(495);
		label.setOriginalX(searchResults.getRelativeX() + 114);
		label.setOriginalY(searchResults.getRelativeY());
		label.setOriginalWidth(95);
		label.setOriginalHeight(32);
		label.setYTextAlignment(1);
		label.revalidate();

		Widget itemName = layer.createChild(-1, WIDGET_TYPE_TEXT);
		itemName.setName(OWN_ITEM_NAME);
		itemName.setText(name);
		itemName.setFontId(495);
		itemName.setOriginalX(searchResults.getRelativeX() + 254);
		itemName.setOriginalY(searchResults.getRelativeY());
		itemName.setOriginalWidth(116);
		itemName.setOriginalHeight(32);
		itemName.setYTextAlignment(1);
		itemName.revalidate();

		Widget icon = layer.createChild(-1, WIDGET_TYPE_ICON);
		icon.setName(OWN_ICON_NAME);
		icon.setItemId(itemId);
		icon.setItemQuantity(1);
		icon.setItemQuantityMode(0);
		icon.setRotationX(550);
		icon.setModelZoom(1031);
		icon.setBorderType(1);
		icon.setOriginalX(searchResults.getRelativeX() + 214);
		icon.setOriginalY(searchResults.getRelativeY());
		icon.setOriginalWidth(36);
		icon.setOriginalHeight(32);
		icon.revalidate();
	}

	@Nullable
	private static Widget findOwnWidget(Widget layer, String name)
	{
		Widget[] children = layer.getDynamicChildren();
		if (children == null)
		{
			return null;
		}
		for (Widget child : children)
		{
			if (child != null && isOwnWidget(child, name))
			{
				return child;
			}
		}
		return null;
	}

	private static boolean isOwnWidget(Widget child, String name)
	{
		String childName = child.getName();
		return name.equals(childName)
			|| (OWN_ROW_NAME.equals(name) && childName != null && childName.startsWith(OWN_ROW_NAME + " "));
	}

	private void configureRow(@Nullable Widget row, int itemId, String name, int x, int y)
	{
		if (row == null)
		{
			return;
		}
		row.setTextColor(16777215);
		row.setOpacity(255);
		row.setFilled(true);
		row.setOriginalX(x);
		row.setOriginalY(y);
		row.setOriginalWidth(256);
		row.setOriginalHeight(32);
		row.setName(OWN_ROW_NAME + " " + NAME_COLOR_PREFIX + name + NAME_COLOR_SUFFIX);
		row.setHasListener(true);
		row.setOnOpListener(SCRIPT_SELECT_SEARCH_ITEM, itemId, OP_SELECT);
		row.setOnKeyListener((Object[]) null);
		row.setAction(0, SELECT_OPTION);
		row.setOnMouseOverListener((JavaScriptCallback) ev -> row.setOpacity(200));
		row.setOnMouseLeaveListener((JavaScriptCallback) ev -> row.setOpacity(255));
		row.revalidate();
	}
}
