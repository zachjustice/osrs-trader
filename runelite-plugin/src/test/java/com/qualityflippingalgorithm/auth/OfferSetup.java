package com.qualityflippingalgorithm.auth;

import com.qualityflippingalgorithm.GeContext;
import com.qualityflippingalgorithm.QfaPlugin;
import com.qualityflippingalgorithm.ui.QfaPanel;
import java.awt.Container;
import java.lang.reflect.Method;
import java.util.function.Consumer;
import javax.swing.SwingUtilities;

/** Simulate the client read without draining queued Sidebar work. */
final class OfferSetup
{
	private OfferSetup()
	{
	}

	static void buy(QfaPlugin plugin, int itemId) throws Exception
	{
		Method setup = GeContext.class.getDeclaredMethod("setup", int.class, boolean.class, GeContext.Prompt.class);
		setup.setAccessible(true);
		Method track = QfaPlugin.class.getDeclaredMethod("trackScreen", GeContext.class);
		track.setAccessible(true);
		track.invoke(plugin, setup.invoke(null, itemId, false, GeContext.Prompt.NONE));
	}

	/** Inspect an existing Offer, or close it with NO_ITEM. */
	static void view(QfaPlugin plugin, int itemId) throws Exception
	{
		Method track = QfaPlugin.class.getDeclaredMethod("trackViewingItem", int.class);
		track.setAccessible(true);
		track.invoke(plugin, itemId);
	}

	/** Inline within an EDT turn, otherwise behind the updates already queued. */
	static void inspect(QfaPanel panel, Consumer<Container> check) throws Exception
	{
		Runnable inspect = () -> check.accept(panel.getWrappedPanel());
		if (SwingUtilities.isEventDispatchThread())
		{
			inspect.run();
		}
		else
		{
			SwingUtilities.invokeAndWait(inspect);
		}
	}
}
