package com.qualityflippingalgorithm.auth;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.security.SecureRandom;
import java.util.Base64;

/**
 * One authorization attempt's PKCE verifier and {@code state}, with the S256
 * challenge derived from the verifier. A fresh instance is generated for every
 * attempt and dropped with it: nothing here is reused or persisted.
 *
 * Each value is 32 random bytes, base64url without padding (43 characters),
 * which is the minimum verifier length RFC 7636 allows and 256 bits of entropy.
 * {@link #toString()} never prints the verifier or state.
 */
final class PkceChallenge
{
	private static final int ENTROPY_BYTES = 32;

	private final String verifier;
	private final String state;
	private final String challenge;

	private PkceChallenge(String verifier, String state)
	{
		this.verifier = verifier;
		this.state = state;
		this.challenge = s256(verifier);
	}

	static PkceChallenge generate(SecureRandom random)
	{
		return new PkceChallenge(randomToken(random), randomToken(random));
	}

	/** base64url(SHA-256(verifier)), the {@code code_challenge} for {@code S256}. */
	static String s256(String verifier)
	{
		try
		{
			byte[] digest = MessageDigest.getInstance("SHA-256").digest(verifier.getBytes(StandardCharsets.US_ASCII));
			return Base64.getUrlEncoder().withoutPadding().encodeToString(digest);
		}
		catch (NoSuchAlgorithmException e)
		{
			// SHA-256 is required of every Java platform.
			throw new IllegalStateException(e);
		}
	}

	private static String randomToken(SecureRandom random)
	{
		byte[] bytes = new byte[ENTROPY_BYTES];
		random.nextBytes(bytes);
		return Base64.getUrlEncoder().withoutPadding().encodeToString(bytes);
	}

	String verifier()
	{
		return verifier;
	}

	String state()
	{
		return state;
	}

	String challenge()
	{
		return challenge;
	}

	@Override
	public String toString()
	{
		return "PkceChallenge{redacted}";
	}
}
