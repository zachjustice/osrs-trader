package com.qualityflippingalgorithm;

import static org.junit.Assert.assertFalse;

import ch.qos.logback.classic.Level;
import ch.qos.logback.classic.Logger;
import ch.qos.logback.classic.encoder.PatternLayoutEncoder;
import ch.qos.logback.classic.spi.ILoggingEvent;
import ch.qos.logback.core.OutputStreamAppender;
import java.io.ByteArrayOutputStream;
import java.nio.charset.StandardCharsets;
import org.slf4j.LoggerFactory;

/** Capture the formatted message and any exception a support log would include. */
public final class TradingLog implements AutoCloseable
{
	private final Logger logger = (Logger) LoggerFactory.getLogger("com.qualityflippingalgorithm");
	private final Level previousLevel = logger.getLevel();
	private final boolean previousAdditive = logger.isAdditive();
	private final ByteArrayOutputStream output = new ByteArrayOutputStream();
	private final OutputStreamAppender<ILoggingEvent> appender = new OutputStreamAppender<>();

	public TradingLog()
	{
		PatternLayoutEncoder encoder = new PatternLayoutEncoder();
		encoder.setContext(logger.getLoggerContext());
		encoder.setCharset(StandardCharsets.UTF_8);
		encoder.setPattern("%level %msg%n%ex");
		encoder.start();
		appender.setContext(logger.getLoggerContext());
		appender.setEncoder(encoder);
		appender.setOutputStream(output);
		appender.start();
		logger.setLevel(Level.ALL);
		logger.setAdditive(false);
		logger.addAppender(appender);
	}

	public String text()
	{
		return output.toString(StandardCharsets.UTF_8);
	}

	public void assertOmits(String... values)
	{
		String log = text();
		for (String value : values)
		{
			assertFalse("log contains " + value, log.contains(value));
		}
	}

	@Override
	public void close()
	{
		logger.detachAppender(appender);
		logger.setLevel(previousLevel);
		logger.setAdditive(previousAdditive);
		appender.stop();
	}
}
