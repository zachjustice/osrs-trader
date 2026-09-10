package com.flipcopilot;

import com.flipcopilot.api.FlipApiClient;
import java.io.IOException;
import javax.inject.Inject;
import javax.inject.Singleton;
import lombok.extern.slf4j.Slf4j;

/**
 * Posts one operator decision (accept/skip) to POST /api/decisions --
 * Change 7 of plans/done/2026_08_22-recommendation-query-layer.md, "Record what the
 * operator does". Pulled out of FlipCopilotPlugin into its own class, taking
 * {@link FlipApiClient} as a constructor dependency, for exactly the reason
 * {@link com.flipcopilot.offers.OfferPusher} is: FlipCopilotPlugin's fields
 * are Guice {@code @Inject}-only and it is not directly instantiable in a
 * test (see FlipCopilotPluginTest's own class comment), so any logic worth
 * unit-testing has to live somewhere else. There is no queue or retry here
 * (unlike OfferPusher) -- each decision is a single fire-and-forget POST,
 * issued once, at the moment of the operator's choice.
 *
 * Fire-and-forget on purpose: {@link #report} never blocks, never retries,
 * and a failure is only ever logged. A decision is a data point for the
 * improvement loop (see the root CLAUDE.md's "Improvement loop" section),
 * not something the recommendations panel can depend on -- see this
 * plugin's own CLAUDE.md "Rule: no automatic fills" for the broader
 * principle that this panel must keep working even when a non-essential
 * network call fails.
 */
@Slf4j
@Singleton
public class DecisionReporter
{
	private final FlipApiClient apiClient;

	@Inject
	public DecisionReporter(FlipApiClient apiClient)
	{
		this.apiClient = apiClient;
	}

	/**
	 * Posts one decision for the item {@code pending} describes. A no-op if
	 * pending is null -- callers pass whatever
	 * {@link RecommendationSession#pendingDecision()} resolved at the moment
	 * of the choice, and null there already means "nothing to report" (see
	 * that method's own doc comment for when that happens).
	 *
	 * @param action "accept" or "skip"
	 */
	public void report(long runId, RecommendationSession.PendingDecision pending, String action)
	{
		if (pending == null)
		{
			return;
		}
		apiClient.postDecision(runId, pending.itemId, action, pending.buy, pending.sell, pending.qty, pending.netUnit,
			new FlipApiClient.PostDecisionCallback()
			{
				@Override
				public void onSuccess()
				{
				}

				@Override
				public void onFailure(IOException e)
				{
					// Logged only -- see the class doc comment. The
					// recommendation the operator already acted on is
					// unaffected; this only costs the improvement loop one
					// data point.
					log.warn("Failed to post {} decision for item {} (run {}): {}", action, pending.itemId, runId, e.toString());
				}
			});
	}
}
