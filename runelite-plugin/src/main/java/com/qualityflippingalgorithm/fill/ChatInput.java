package com.qualityflippingalgorithm.fill;

import net.runelite.api.Client;
import net.runelite.api.gameval.VarClientID;

/**
 * Reads whether the chat line (public, clan or private) currently holds typed
 * text, from the client string varc the chatbox input script maintains, so no
 * Widget is touched.
 *
 * The varc is only updated after the client script has consumed a keystroke,
 * so the first key of a fresh line still reaches our hotkey listener: at that
 * moment the line is genuinely empty. Every later key of the same line is
 * suppressed. Must be called on the client thread.
 */
public final class ChatInput
{
	private ChatInput()
	{
	}

	public static boolean hasTypedText(Client client)
	{
		String typed = client.getVarcStrValue(VarClientID.CHATINPUT);
		return typed != null && !typed.isEmpty();
	}
}
