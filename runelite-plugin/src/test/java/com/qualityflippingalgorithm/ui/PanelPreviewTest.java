package com.qualityflippingalgorithm.ui;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertThrows;
import static org.junit.Assert.assertTrue;

import java.awt.image.BufferedImage;
import java.nio.file.Files;
import java.nio.file.Path;
import javax.imageio.ImageIO;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

public class PanelPreviewTest
{
	@Rule public TemporaryFolder temp = new TemporaryFolder();

	@Test
	public void invalidModesNeverWriteAFallback() throws Exception
	{
		Path file = temp.getRoot().toPath().resolve("invalid.png");
		for (String mode : new String[]{"slots-filleed", "stats-details", "quote-bottom-details", "history-typo"})
		{
			IllegalArgumentException error = assertThrows(IllegalArgumentException.class,
				() -> PanelPreview.main(new String[]{file.toString(), mode}));
			assertTrue(error.getMessage().contains(mode));
			assertFalse(Files.exists(file));
		}
	}

	@Test
	public void singleAndBatchRendersAgreeRegardlessOfPriorPanels() throws Exception
	{
		Path root = temp.getRoot().toPath();
		Path single = root.resolve("single.png");
		String example = "large-order-details-bottom";
		PanelPreview.main(new String[]{single.toString(), example});
		Path all = root.resolve("all");
		PanelPreview.main(new String[]{all.toString(), "all"});
		try (java.util.stream.Stream<Path> files = Files.list(all))
		{
			assertEquals(PanelPreview.MODES.size(), files.count());
		}
		for (String mode : PanelPreview.MODES)
		{
			BufferedImage image = ImageIO.read(all.resolve(mode + ".png").toFile());
			assertEquals(mode, 242, image.getWidth());
			assertEquals(mode, 600, image.getHeight());
		}
		assertArrayEquals(Files.readAllBytes(single), Files.readAllBytes(all.resolve(example + ".png")));
	}
}
