package com.qualityflippingalgorithm.auth;

import java.nio.file.Paths;
import java.time.Duration;

/**
 * Another process holding one saved connection's lock, for
 * {@link ConnectionStoreTest}: it takes the lock, prints {@code LOCKED}, and
 * keeps it until its standard input closes.
 */
public final class ConnectionLockHolder
{
	public static void main(String[] args) throws Exception
	{
		ConnectionStore store = SessionHarness.store(Paths.get(args[0]));
		store.locked(ServerOrigin.parse(args[1]), Duration.ofSeconds(10), file -> {
			System.out.println("LOCKED");
			System.out.flush();
			try
			{
				while (System.in.read() >= 0)
				{
					// hold until the parent closes our input
				}
			}
			catch (java.io.IOException e)
			{
				// parent went away
			}
			return null;
		});
	}
}
