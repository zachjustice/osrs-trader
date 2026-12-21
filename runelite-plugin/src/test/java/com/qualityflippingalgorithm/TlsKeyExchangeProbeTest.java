package com.qualityflippingalgorithm;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assume.assumeTrue;

import java.io.InputStream;
import java.io.OutputStream;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.security.KeyStore;
import java.security.cert.CertificateFactory;
import java.util.Properties;
import javax.net.ssl.SSLContext;
import javax.net.ssl.TrustManagerFactory;
import javax.net.ssl.X509TrustManager;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.internal.Version;
import org.junit.Test;

/**
 * Driven by e2e/runelite_tls_keyexchange_test.go (docs/deployment.md, RuneLite
 * key exchange). The Go side runs the TLS servers and reads which group each
 * handshake chose; this side is the client RuneLite gives the plugin: OkHttp
 * over the runtime's JSSE, with JSSE's default named groups. Only the trust
 * store changes, to the fixture CA, so the handshake offers what a RuneLite
 * session on this runtime offers.
 *
 * <p>It records the runtime and each server's answer in a report file, and
 * asserts nothing about the group: whether this runtime can negotiate a
 * hybrid group is the reading, judged on the Go side against the ClientHello.
 */
public class TlsKeyExchangeProbeTest
{
	@Test
	public void recordsTheNegotiatedGroupPerServer() throws Exception
	{
		String reportFile = System.getenv("FLIP_TLS_PROBE_REPORT");
		assumeTrue("run by the TLS key exchange e2e test", reportFile != null);
		OkHttpClient http = trustingOnly(Paths.get(required("FLIP_TLS_PROBE_CA_FILE")));

		Properties report = new Properties();
		for (String key : new String[] {"java.runtime.version", "java.vendor", "java.vm.name", "os.name", "os.arch"})
		{
			report.setProperty(key, System.getProperty(key, ""));
		}
		report.setProperty("okhttp.version", Version.userAgent());
		// Unset means JSSE's built-in default list, which is what RuneLite uses.
		report.setProperty("jdk.tls.namedGroups", System.getProperty("jdk.tls.namedGroups", ""));

		for (String entry : required("FLIP_TLS_PROBE_URLS").split(","))
		{
			String[] pair = entry.split("=", 2);
			try (Response response = http.newCall(new Request.Builder().url(pair[1]).build()).execute())
			{
				assertEquals(pair[0] + " status", 200, response.code());
				assertNotNull(pair[0] + " handshake", response.handshake());
				report.setProperty(pair[0] + ".protocol", response.handshake().tlsVersion().javaName());
				// The server names the group it negotiated; JSSE exposes no API for it.
				report.setProperty(pair[0] + ".group", response.body().string().trim());
			}
		}
		try (OutputStream out = Files.newOutputStream(Paths.get(reportFile)))
		{
			report.store(out, "RuneLite OkHttp/JSSE key exchange");
		}
	}

	private static OkHttpClient trustingOnly(Path caFile) throws Exception
	{
		KeyStore store = KeyStore.getInstance(KeyStore.getDefaultType());
		store.load(null, null);
		try (InputStream in = Files.newInputStream(caFile))
		{
			store.setCertificateEntry("fixture", CertificateFactory.getInstance("X.509").generateCertificate(in));
		}
		TrustManagerFactory factory = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm());
		factory.init(store);
		X509TrustManager trust = (X509TrustManager) factory.getTrustManagers()[0];
		SSLContext context = SSLContext.getInstance("TLS");
		context.init(null, new X509TrustManager[] {trust}, null);
		return new OkHttpClient.Builder().sslSocketFactory(context.getSocketFactory(), trust).build();
	}

	private static String required(String name)
	{
		String value = System.getenv(name);
		if (value == null || value.isEmpty())
		{
			throw new IllegalStateException(name + " is required");
		}
		return value;
	}
}
