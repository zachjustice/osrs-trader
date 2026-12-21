package com.qualityflippingalgorithm.auth;

/**
 * The seam between Log out and {@code POST /api/auth/revoke}: ends the
 * credential family a saved refresh credential belongs to, with no access
 * credential.
 */
interface FamilyRevoker
{
	/**
	 * Starts one revocation of {@code refreshToken}'s family; the returned handle
	 * cancels it. {@link SessionEnder.Result#onEnded} means the server answered
	 * 200; every other outcome is {@link SessionEnder.Result#onUnconfirmed}.
	 */
	Scheduler.Cancellable revoke(ServerOrigin origin, String refreshToken, SessionEnder.Result result);
}
