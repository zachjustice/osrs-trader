package com.qualityflippingalgorithm.auth;

import com.qualityflippingalgorithm.api.PluginCredential;
import okhttp3.Request;

/**
 * The bearer for one personal request, handed out by {@link PluginSession}
 * only while it is connected. It is captured at request time with the
 * session generation and identity it belongs to: report a 401 or 403 back
 * with it, and check {@link PluginSession#isCurrent} before applying the
 * response, so a reply that outlived its session changes nothing.
 *
 * The bearer goes only to the configured origin: {@link #sign} refuses any
 * other, and {@link #credential()} builds every URL from that origin.
 */
public final class SessionAuthorization
{
	private final PluginSession issuer;
	private final long generation;
	private final long bindingEpoch;
	private final ServerOrigin origin;
	private final PluginIdentity identity;
	private final AccessToken token;

	SessionAuthorization(PluginSession issuer, long generation, long bindingEpoch, ServerOrigin origin, PluginIdentity identity,
		AccessToken token)
	{
		this.issuer = issuer;
		this.generation = generation;
		this.bindingEpoch = bindingEpoch;
		this.origin = origin;
		this.identity = identity;
		this.token = token;
	}

	public long generation()
	{
		return generation;
	}

	/** Distinguishes a replacement connection from an in-place renewal of this binding. */
	public long bindingEpoch()
	{
		return bindingEpoch;
	}

	/** True when {@code session} issued this; generations are counted per session instance. */
	boolean issuedBy(PluginSession session)
	{
		return issuer == session;
	}

	public ServerOrigin origin()
	{
		return origin;
	}

	public PluginIdentity identity()
	{
		return identity;
	}

	/** The credential the authenticated transport ({@code FlipApiClient}) takes. */
	public PluginCredential credential()
	{
		return new PluginCredential(origin.url().toString(), token.value(), identity.deviceId());
	}

	/**
	 * {@code request} with this bearer added. Send it with a client that
	 * follows no redirect, as {@code FlipApiClient}'s authenticated calls do.
	 *
	 * @throws IllegalArgumentException when {@code request} is not for the configured origin
	 */
	public Request sign(Request request)
	{
		if (!origin.sameOrigin(request.url()))
		{
			throw new IllegalArgumentException("a personal request may go only to the configured server origin");
		}
		return request.newBuilder().header("Authorization", "Bearer " + token.value()).build();
	}

	@Override
	public String toString()
	{
		return "SessionAuthorization{generation=" + generation + ", origin=" + origin + ", identity=" + identity
			+ ", token=redacted}";
	}
}
