package com.flipcopilot.ui;

import com.flipcopilot.api.ShortlistItem;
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
	private static final int HEIGHT = 560;

	public static void main(String[] args) throws Exception
	{
		Gson gson = new Gson();
		ShortlistItem item = gson.fromJson("{\"item_id\":561,\"name\":\"Nature rune\",\"buy\":158,\"sell\":167,"
			+ "\"qty\":1232,\"net_unit\":7.2,\"e_profit\":8640,\"score\":21400,\"insta_buy\":167,"
			+ "\"insta_sell\":156,\"last_buy_price\":155,\"last_sell_price\":null}", ShortlistItem.class);

		com.flipcopilot.api.ItemQuote quote = gson.fromJson("{\"item_id\":1965,\"name\":\"Cabbage\","
			+ "\"buy\":2,\"sell\":4,\"qty\":11000,\"net_unit\":1.8,\"e_profit\":19800,\"score\":4100,"
			+ "\"rejected\":\"volume concentration\",\"insta_buy\":4,\"insta_sell\":2,"
			+ "\"last_buy_price\":3,\"last_sell_price\":5}", com.flipcopilot.api.ItemQuote.class);

		com.flipcopilot.api.TaxConfigCache taxConfigCache = new com.flipcopilot.api.TaxConfigCache();
		taxConfigCache.set(new com.flipcopilot.api.TaxConfig(0.02d, 5_000_000L, 50,
			java.util.Collections.emptyList()));

		FlipCopilotPanel panel = new FlipCopilotPanel(() -> {}, null, taxConfigCache);
		panel.setHotkeys("Tab", "E");
		String mode = args.length > 1 ? args[1] : "candidate";
		if ("quote".equals(mode))
		{
			panel.showViewingQuote(quote);
		}
		else if ("empty".equals(mode))
		{
			panel.showNoCandidates();
		}
		else if ("offline".equals(mode))
		{
			panel.showShortlistUnreachable();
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
}
