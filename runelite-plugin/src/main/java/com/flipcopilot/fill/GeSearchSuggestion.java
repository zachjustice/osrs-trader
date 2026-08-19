package com.flipcopilot.fill;

import com.flipcopilot.api.ShortlistItem;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.Client;
import net.runelite.api.MenuAction;
import net.runelite.api.widgets.JavaScriptCallback;
import net.runelite.api.widgets.Widget;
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
 * The search-results container (162, 52) reserves index 0-3 for the row:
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
 *     ({@link Widget#createChild}).
 * A row already carrying this class's own label text also counts as
 * "already exists" for the varp-2674 check, so repeated calls while the
 * search screen stays open (e.g. one per Skip) update the same row instead
 * of stacking a duplicate.
 */
@Singleton
public class GeSearchSuggestion
{
	private static final int SEARCH_GROUP = 162;
	private static final int SEARCH_RESULTS_CHILD = 52;

	private static final int VARP_LAST_SEARCH_ITEM = 2674;
	private static final int VARBIT_SHOW_LAST_SEARCH = 10295;

	// Widget types passed to createChild -- 3 (clickable sprite/box), 4
	// (text), 5 (item/model icon). Copied verbatim from the decompile;
	// RuneLite's WidgetType enum wasn't trusted here since this if3 layer's
	// exact type semantics weren't independently confirmed.
	private static final int WIDGET_TYPE_ROW = 3;
	private static final int WIDGET_TYPE_TEXT = 4;
	private static final int WIDGET_TYPE_ICON = 5;

	// Same script id/params the client's own search rows use to select an
	// item on click (op) or Enter (key) -- copied verbatim from the
	// decompile, undocumented elsewhere.
	private static final int SCRIPT_SELECT_SEARCH_ITEM = 754;
	private static final int OP_SELECT = 84;
	private static final int KEY_SELECT = -2147483640;

	private static final String NAME_COLOR_PREFIX = "<col=ff9040>";
	private static final String NAME_COLOR_SUFFIX = "</col>";
	private static final String LABEL_TEXT = "Suggested item:";
	private static final String SELECT_OPTION = "Select";

	private final Client client;
	private final ClientThread clientThread;

	@Inject
	public GeSearchSuggestion(Client client, ClientThread clientThread)
	{
		this.client = client;
		this.clientThread = clientThread;
	}

	/**
	 * Shows `item` as the Item Search screen's search-suggestion row. No-op if
	 * that screen isn't currently open. Safe to call from any thread.
	 */
	public void show(ShortlistItem item)
	{
		int itemId = item.getItemId();
		String name = item.getName();
		clientThread.invokeLater(() -> {
			Widget searchResults = client.getWidget(SEARCH_GROUP, SEARCH_RESULTS_CHILD);
			if (searchResults == null || searchResults.isHidden())
			{
				return;
			}
			boolean rowAlreadyExists = client.getVarpValue(VARP_LAST_SEARCH_ITEM) != -1 || ownRowExists(searchResults);
			boolean nativeFeatureWouldBuildIt = client.getVarbitValue(VARBIT_SHOW_LAST_SEARCH) == 0;
			if (rowAlreadyExists && nativeFeatureWouldBuildIt && updateRow(searchResults, itemId, name))
			{
				return;
			}
			createRow(searchResults, itemId, name);
		});
	}

	/**
	 * Clicks the search-suggestion row, as if the player had clicked it
	 * themselves -- the hotkey form of the one-click shortcut the row itself
	 * already offers. No-op if the Item Search screen isn't open, or no row
	 * exists to select (e.g. the player has never searched anything and the
	 * native "remember last search" client setting is off, so the game
	 * never built one -- see the class doc comment). Safe to call from any
	 * thread.
	 */
	public void selectPrevious()
	{
		clientThread.invokeLater(() -> {
			Widget searchResults = client.getWidget(SEARCH_GROUP, SEARCH_RESULTS_CHILD);
			if (searchResults == null || searchResults.isHidden())
			{
				return;
			}
			Widget row = searchResults.getChild(0);
			if (row == null)
			{
				return;
			}
			int id = WidgetSearch.indexOf(row.getActions(), SELECT_OPTION) + 1;
			if (id <= 0)
			{
				return;
			}
			client.menuAction(row.getIndex(), row.getId(), MenuAction.CC_OP, id, -1, SELECT_OPTION, "");
		});
	}

	private boolean ownRowExists(Widget searchResults)
	{
		Widget[] children = searchResults.getChildren();
		if (children == null)
		{
			return false;
		}
		for (Widget child : children)
		{
			if (child != null && LABEL_TEXT.equals(child.getText()))
			{
				return true;
			}
		}
		return false;
	}

	/** Overwrites an already-built row in place. Returns false (caller falls back to createRow) if index 0/2/3 aren't there to overwrite. */
	private boolean updateRow(Widget searchResults, int itemId, String name)
	{
		Widget row = searchResults.getChild(0);
		Widget itemName = searchResults.getChild(2);
		Widget icon = searchResults.getChild(3);
		if (row == null || itemName == null || icon == null)
		{
			return false;
		}
		configureRow(row, itemId, name);
		itemName.setText(name);
		itemName.revalidate();
		icon.setItemId(itemId);
		icon.revalidate();
		return true;
	}

	private void createRow(Widget searchResults, int itemId, String name)
	{
		configureRow(searchResults.createChild(0, WIDGET_TYPE_ROW), itemId, name);

		Widget label = searchResults.createChild(1, WIDGET_TYPE_TEXT);
		label.setText(LABEL_TEXT);
		label.setFontId(495);
		label.setOriginalX(114);
		label.setOriginalY(0);
		label.setOriginalWidth(95);
		label.setOriginalHeight(32);
		label.setYTextAlignment(1);
		label.revalidate();

		Widget itemName = searchResults.createChild(2, WIDGET_TYPE_TEXT);
		itemName.setText(name);
		itemName.setFontId(495);
		itemName.setOriginalX(254);
		itemName.setOriginalY(0);
		itemName.setOriginalWidth(116);
		itemName.setOriginalHeight(32);
		itemName.setYTextAlignment(1);
		itemName.revalidate();

		Widget icon = searchResults.createChild(3, WIDGET_TYPE_ICON);
		icon.setItemId(itemId);
		icon.setItemQuantity(1);
		icon.setItemQuantityMode(0);
		icon.setRotationX(550);
		icon.setModelZoom(1031);
		icon.setBorderType(1);
		icon.setOriginalX(214);
		icon.setOriginalY(0);
		icon.setOriginalWidth(36);
		icon.setOriginalHeight(32);
		icon.revalidate();
	}

	private void configureRow(@Nullable Widget row, int itemId, String name)
	{
		if (row == null)
		{
			return;
		}
		row.setTextColor(16777215);
		row.setOpacity(255);
		row.setFilled(true);
		row.setOriginalX(114);
		row.setOriginalY(0);
		row.setOriginalWidth(256);
		row.setOriginalHeight(32);
		row.setName(NAME_COLOR_PREFIX + name + NAME_COLOR_SUFFIX);
		row.setHasListener(true);
		row.setOnOpListener(SCRIPT_SELECT_SEARCH_ITEM, itemId, OP_SELECT);
		row.setOnKeyListener(SCRIPT_SELECT_SEARCH_ITEM, itemId, KEY_SELECT);
		row.setAction(0, SELECT_OPTION);
		row.setOnMouseOverListener((JavaScriptCallback) ev -> row.setOpacity(200));
		row.setOnMouseLeaveListener((JavaScriptCallback) ev -> row.setOpacity(255));
		row.revalidate();
	}
}
