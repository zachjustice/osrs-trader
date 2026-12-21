package com.qualityflippingalgorithm.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertTrue;

import java.security.SecureRandom;
import org.junit.Test;

public class PkceChallengeTest
{
	@Test
	public void s256MatchesTheRfc7636Vector()
	{
		assertEquals("E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
			PkceChallenge.s256("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"));
	}

	@Test
	public void everyAttemptGetsFreshHighEntropyValuesThatMeetTheServerGrammar()
	{
		SecureRandom random = new SecureRandom();
		PkceChallenge first = PkceChallenge.generate(random);
		PkceChallenge second = PkceChallenge.generate(random);

		assertNotEquals(first.verifier(), second.verifier());
		assertNotEquals(first.state(), second.state());
		assertNotEquals(first.verifier(), first.state());
		assertTrue(first.verifier().matches("[A-Za-z0-9_-]{43}"));
		assertTrue(first.state().matches("[A-Za-z0-9_-]{43}"));
		assertEquals(PkceChallenge.s256(first.verifier()), first.challenge());
		assertEquals(43, first.challenge().length());
	}

	@Test
	public void toStringDoesNotPrintTheSecrets()
	{
		PkceChallenge pkce = PkceChallenge.generate(new SecureRandom());
		assertFalse(pkce.toString().contains(pkce.verifier()));
		assertFalse(pkce.toString().contains(pkce.state()));
		assertFalse(pkce.toString().contains(pkce.challenge()));
	}
}
