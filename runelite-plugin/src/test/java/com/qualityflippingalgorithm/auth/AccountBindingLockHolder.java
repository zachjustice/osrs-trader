package com.qualityflippingalgorithm.auth;

import java.nio.channels.FileChannel;
import java.nio.channels.FileLock;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.nio.file.StandardOpenOption;

/** Holds an Account binding lock in another JVM until standard input closes. */
public final class AccountBindingLockHolder
{
	public static void main(String[] args) throws Exception
	{
		Path path = Paths.get(args[0]);
		try (FileChannel channel = FileChannel.open(path, StandardOpenOption.WRITE);
			FileLock ignored = channel.lock())
		{
			System.out.println("LOCKED");
			System.out.flush();
			while (System.in.read() >= 0)
			{
				// The parent releases the lock by closing standard input.
			}
		}
	}
}
