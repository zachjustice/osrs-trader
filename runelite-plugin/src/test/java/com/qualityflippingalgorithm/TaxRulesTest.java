package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.TaxConfig;
import java.util.Collections;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;

public class TaxRulesTest
{
	private static final String A = "http://127.0.0.1:1234";
	private static final String B = "http://127.0.0.1:1235";
	private static final TaxConfig OLDER = new TaxConfig(0.01, 100, 1, Collections.emptyList());
	private static final TaxConfig NEWER = new TaxConfig(0.02, 200, 2, Collections.emptyList());

	@Test
	public void sendingLoadsAndAnAnswerMakesTheRulesReady()
	{
		TaxRules rules = TaxRules.INITIAL.forOrigin(A);
		assertEquals(TaxRules.Phase.UNKNOWN, rules.phase());
		rules = rules.send();
		assertEquals(TaxRules.Phase.LOADING, rules.phase());
		rules = rules.succeeded(rules.lastRequest(), NEWER);
		assertEquals(TaxRules.Phase.READY, rules.phase());
		assertEquals(NEWER, rules.config());
	}

	@Test
	public void anOlderAnswerArrivingLateDoesNotRollBackANewerOne()
	{
		TaxRules rules = TaxRules.INITIAL.forOrigin(A).send();
		TaxRules.Request first = rules.lastRequest();
		rules = rules.send();
		TaxRules.Request second = rules.lastRequest();

		rules = rules.succeeded(second, NEWER).succeeded(first, OLDER);

		assertEquals(NEWER, rules.config());
		assertEquals(TaxRules.Phase.READY, rules.phase());
	}

	@Test
	public void aFailureKeepsTheLastGoodRulesAsStale()
	{
		TaxRules rules = TaxRules.INITIAL.forOrigin(A).send();
		rules = rules.succeeded(rules.lastRequest(), OLDER).send();
		rules = rules.failed(rules.lastRequest());
		assertEquals(TaxRules.Phase.STALE, rules.phase());
		assertEquals(OLDER, rules.config());
	}

	@Test
	public void aFailureBeforeAnyAnswerLeavesNoRules()
	{
		TaxRules rules = TaxRules.INITIAL.forOrigin(A).send();
		rules = rules.failed(rules.lastRequest());
		assertEquals(TaxRules.Phase.STALE, rules.phase());
		assertNull(rules.config());
	}

	@Test
	public void anOlderFailureCannotMarkANewerAnswerStale()
	{
		TaxRules rules = TaxRules.INITIAL.forOrigin(A).send();
		TaxRules.Request first = rules.lastRequest();
		rules = rules.send();
		rules = rules.succeeded(rules.lastRequest(), NEWER).failed(first);
		assertEquals(TaxRules.Phase.READY, rules.phase());
		assertEquals(NEWER, rules.config());
	}

	@Test
	public void anOlderAnswerStillReplacesStaleRulesAfterANewerFailure()
	{
		TaxRules rules = TaxRules.INITIAL.forOrigin(A).send();
		rules = rules.succeeded(rules.lastRequest(), OLDER).send();
		TaxRules.Request second = rules.lastRequest();
		rules = rules.send();
		rules = rules.failed(rules.lastRequest()).succeeded(second, NEWER);
		assertEquals(TaxRules.Phase.READY, rules.phase());
		assertEquals(NEWER, rules.config());
	}

	@Test
	public void anOriginSwitchDropsTheRulesAndEveryEarlierReply()
	{
		TaxRules rules = TaxRules.INITIAL.forOrigin(A).send();
		TaxRules.Request fromA = rules.lastRequest();
		rules = rules.forOrigin(B);
		assertEquals(TaxRules.Phase.UNKNOWN, rules.phase());
		assertNull(rules.config());
		rules = rules.succeeded(fromA, OLDER).failed(fromA);
		assertEquals(TaxRules.Phase.UNKNOWN, rules.phase());
		assertNull(rules.config());
	}

	@Test
	public void returningToAnOriginIgnoresRepliesFromItsEarlierBinding()
	{
		TaxRules rules = TaxRules.INITIAL.forOrigin(A).send();
		TaxRules.Request earlierA = rules.lastRequest();
		rules = rules.forOrigin(B).forOrigin(A).send();
		TaxRules.Request laterA = rules.lastRequest();
		rules = rules.succeeded(earlierA, OLDER);
		assertNull(rules.config());
		rules = rules.succeeded(laterA, NEWER).succeeded(earlierA, OLDER);
		assertEquals(NEWER, rules.config());
	}

	@Test
	public void theSameOriginKeepsItsRules()
	{
		TaxRules rules = TaxRules.INITIAL.forOrigin(A).send();
		rules = rules.succeeded(rules.lastRequest(), NEWER);
		assertEquals(rules, rules.forOrigin(A));
	}
}
