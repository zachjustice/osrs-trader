package com.qualityflippingalgorithm.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import okhttp3.OkHttpClient;
import org.junit.Test;

/**
 * The refresh client's classification: only a strictly shaped success with a
 * well-formed refresh credential is issued, only an OAuth invalid_grant is
 * definitive, and the call is bounded and sent once. The wire shape is pinned
 * through {@link SavedConnectionSessionTest}.
 */
public class OkHttpTokenRefreshTest
{
	private static final String REFRESH = ConnectionStoreTest.REFRESH_A;

	private static String success(String refreshMember)
	{
		return "{\"access_token\":\"a\",\"token_type\":\"Bearer\",\"expires_in\":3600,\"scope\":\"trades:read\""
			+ refreshMember + "}";
	}

	@Test
	public void aRefreshSuccessMustCarryAWellFormedReplacement()
	{
		AccessToken issued = OkHttpTokenExchange.parse(success(",\"refresh_token\":\"" + REFRESH + "\""), true);
		assertEquals(REFRESH, issued.refreshToken());
		assertNull(issued.withoutRefresh().refreshToken());
		assertFalse(issued.toString().contains(REFRESH));
		assertNull("missing", OkHttpTokenExchange.parse(success(""), true));
		assertNull("not a 256-bit value", OkHttpTokenExchange.parse(success(",\"refresh_token\":\"short\""), true));
		assertNull("not a string", OkHttpTokenExchange.parse(success(",\"refresh_token\":7"), true));
	}

	@Test
	public void theCodeExchangeAcceptsAnAnswerWithoutARefreshCredential()
	{
		assertNull(OkHttpTokenExchange.parse(success(""), false).refreshToken());
		assertEquals(REFRESH, OkHttpTokenExchange.parse(success(",\"refresh_token\":\"" + REFRESH + "\""), false)
			.refreshToken());
		assertNull("a malformed one is still refused", OkHttpTokenExchange.parse(success(",\"refresh_token\":\"\""), false));
	}

	@Test
	public void aRecoveryWithoutAccessCarriesOnlyTheReplacement()
	{
		String refreshOnly = "{\"token_type\":\"Bearer\",\"scope\":\"trades:read\",\"refresh_token\":\"" + REFRESH + "\"}";
		assertEquals(REFRESH, OkHttpTokenExchange.parseRefreshOnly(refreshOnly));
		assertNull("never an access credential", OkHttpTokenExchange.parse(refreshOnly, true));
		assertNull("not with an access credential", OkHttpTokenExchange.parseRefreshOnly(
			success(",\"refresh_token\":\"" + REFRESH + "\"")));
		for (String half : new String[] {
			"{\"access_token\":\"a\",\"token_type\":\"Bearer\",\"scope\":\"s\",\"refresh_token\":\"" + REFRESH + "\"}",
			"{\"expires_in\":0,\"token_type\":\"Bearer\",\"scope\":\"s\",\"refresh_token\":\"" + REFRESH + "\"}",
			"{\"token_type\":\"Bearer\",\"scope\":\"s\",\"refresh_token\":\"short\"}",
			"{\"token_type\":\"MAC\",\"scope\":\"s\",\"refresh_token\":\"" + REFRESH + "\"}",
			"{\"token_type\":\"Bearer\",\"refresh_token\":\"" + REFRESH + "\"}",
		})
		{
			assertNull(half, OkHttpTokenExchange.parseRefreshOnly(half));
			assertNull(half, OkHttpTokenExchange.parse(half, true));
		}
	}

	@Test
	public void onlyAnOAuthInvalidGrantIsDefinitive()
	{
		assertTrue(OkHttpTokenRefresh.isInvalidGrant("{\"error\":\"invalid_grant\",\"error_description\":\"x\"}"));
		assertFalse(OkHttpTokenRefresh.isInvalidGrant("{\"error\":\"invalid_request\"}"));
		assertFalse(OkHttpTokenRefresh.isInvalidGrant("{\"detail\":\"invalid_grant\"}"));
		assertFalse(OkHttpTokenRefresh.isInvalidGrant("invalid_grant"));
		assertFalse(OkHttpTokenRefresh.isInvalidGrant(""));
	}

	@Test
	public void theCallIsBoundedSentOnceAndFollowsNoRedirect() throws Exception
	{
		java.lang.reflect.Field field = OkHttpTokenRefresh.class.getDeclaredField("client");
		field.setAccessible(true);
		OkHttpClient client = (OkHttpClient) field.get(new OkHttpTokenRefresh(new OkHttpClient()));
		assertEquals(OkHttpTokenRefresh.CALL_TIMEOUT.toMillis(), client.callTimeoutMillis());
		assertFalse(client.followRedirects());
		assertFalse(client.followSslRedirects());
		assertFalse(client.retryOnConnectionFailure());
	}
}
