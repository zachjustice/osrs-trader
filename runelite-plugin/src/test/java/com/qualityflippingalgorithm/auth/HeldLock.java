package com.qualityflippingalgorithm.auth;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.nio.file.Paths;
import java.util.List;
import java.util.concurrent.FutureTask;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;

/** Own the child from startup through release, including a failed handshake. */
final class HeldLock implements AutoCloseable
{
	private final Process child;

	private HeldLock(Process child)
	{
		this.child = child;
	}

	static HeldLock start(Class<?> holder, String... args) throws Exception
	{
		ProcessBuilder builder = new ProcessBuilder(Paths.get(System.getProperty("java.home"), "bin", "java").toString(),
			"-cp", System.getProperty("java.class.path"), holder.getName());
		builder.command().addAll(List.of(args));
		Process child = builder.redirectError(ProcessBuilder.Redirect.INHERIT).start();
		try
		{
			FutureTask<String> signal = new FutureTask<>(() ->
				new BufferedReader(new InputStreamReader(child.getInputStream(), StandardCharsets.UTF_8)).readLine());
			Thread reader = new Thread(signal, "lock-signal");
			reader.setDaemon(true);
			reader.start();
			String line = signal.get(10, TimeUnit.SECONDS);
			if (!"LOCKED".equals(line))
			{
				throw new AssertionError(holder.getName() + " expected LOCKED, got " + (line == null ? "EOF" : line));
			}
			return new HeldLock(child);
		}
		catch (Throwable failure)
		{
			stop(child);
			if (failure instanceof TimeoutException)
			{
				throw new AssertionError(holder.getName() + " did not report LOCKED within 10s", failure);
			}
			throw failure;
		}
	}

	@Override
	public void close() throws Exception
	{
		try
		{
			child.getOutputStream().close();
			if (!child.waitFor(5, TimeUnit.SECONDS) || child.exitValue() != 0)
			{
				throw new AssertionError("Lock holder failed to exit cleanly after release: " + child);
			}
		}
		finally
		{
			stop(child);
		}
	}

	private static void stop(Process child) throws InterruptedException
	{
		if (child.isAlive() && !child.destroyForcibly().waitFor(5, TimeUnit.SECONDS))
		{
			throw new AssertionError("Could not stop lock holder " + child);
		}
	}
}
