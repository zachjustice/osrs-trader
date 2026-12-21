package com.qualityflippingalgorithm.fill;

import javax.inject.Inject;
import javax.inject.Singleton;
import lombok.extern.slf4j.Slf4j;
import net.runelite.api.Client;
import net.runelite.api.widgets.Widget;
import net.runelite.client.callback.ClientThread;

/**
 * Diagnostic only: writes the chatbox (162) and GE (465) widget trees plus
 * the chatbox-state varc to the log, one {@code [DUMP]} line per widget, so
 * a client update that moves widget ids or varc values can be diagnosed from
 * one capture per screen. Reachable only from the dev client's F9 hotkey
 * (QfaPlugin.DEV_BUILD) and never writes to the game (ADR-0004).
 */
@Singleton
@Slf4j
public class WidgetDumper
{
	private static final int[] GROUPS = {162, 465};
	private static final int MAX_CHILD = 120;
	private static final int MAX_DEPTH = 2;

	private final Client client;
	private final ClientThread clientThread;

	@Inject
	public WidgetDumper(Client client, ClientThread clientThread)
	{
		this.client = client;
		this.clientThread = clientThread;
	}

	/** Safe to call from any thread. */
	public void dump(String label)
	{
		clientThread.invokeLater(() -> {
			log.warn("[DUMP] ===== {} varc5={} varp2674(lastSearch)={} varbit10295(showLast)={} =====", label,
				client.getVarcIntValue(5), client.getVarpValue(2674), client.getVarbitValue(10295));
			for (int group : GROUPS)
			{
				for (int child = 0; child < MAX_CHILD; child++)
				{
					Widget w = client.getWidget(group, child);
					if (w != null)
					{
						dumpWidget(w, group + "," + child, 0);
					}
				}
			}
			log.warn("[DUMP] ===== end {} =====", label);
		});
	}

	private void dumpWidget(Widget w, String path, int depth)
	{
		boolean hidden = w.isHidden();
		String text = w.getText();
		String name = w.getName();
		// Skip empty hidden noise, but keep every hidden widget that carries text.
		if (hidden && (text == null || text.isEmpty()) && depth > 0)
		{
			return;
		}
		log.warn("[DUMP] {} id={} type={} hidden={} self_hidden={} keyListener={} text='{}' name='{}' sprite={} bounds={},{} {}x{}",
			path, w.getId(), w.getType(), hidden, w.isSelfHidden(), w.getOnKeyListener() != null, text, name, w.getSpriteId(),
			w.getCanvasLocation() != null ? w.getCanvasLocation().getX() : -1,
			w.getCanvasLocation() != null ? w.getCanvasLocation().getY() : -1,
			w.getWidth(), w.getHeight());
		if (!hidden && text != null && !text.isEmpty())
		{
			log.warn("[DUMP]   style {} font={} color={} xAlign={} yAlign={} shadow={} opacity={} listener={} actions={} relXY={},{} origXY={},{} origSize={}x{} posModes={},{} sizeModes={},{}",
				path, w.getFontId(), Integer.toHexString(w.getTextColor()), w.getXTextAlignment(), w.getYTextAlignment(),
				w.getTextShadowed(), w.getOpacity(), w.hasListener(), java.util.Arrays.toString(w.getActions()),
				w.getRelativeX(), w.getRelativeY(), w.getOriginalX(), w.getOriginalY(), w.getOriginalWidth(), w.getOriginalHeight(),
				w.getXPositionMode(), w.getYPositionMode(), w.getWidthMode(), w.getHeightMode());
		}
		if (depth >= MAX_DEPTH)
		{
			return;
		}
		Widget[] kids = w.getChildren();
		if (kids == null)
		{
			return;
		}
		for (int i = 0; i < kids.length; i++)
		{
			if (kids[i] != null)
			{
				dumpWidget(kids[i], path + "/" + i, depth + 1);
			}
		}
	}
}
