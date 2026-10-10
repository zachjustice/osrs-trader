package com.flipcopilot.api;

import com.flipcopilot.FlipCopilotConfig;
import com.flipcopilot.offers.OfferObservation;
import com.google.gson.Gson;
import com.google.gson.JsonElement;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import com.google.gson.annotations.SerializedName;
import java.io.IOException;
import java.math.BigDecimal;
import java.math.BigInteger;
import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;
import java.util.Collection;
import java.util.Collections;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.function.Consumer;
import javax.inject.Inject;
import okhttp3.Call;
import okhttp3.Callback;
import okhttp3.CookieJar;
import okhttp3.Dispatcher;
import okhttp3.HttpUrl;
import okhttp3.MediaType;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.RequestBody;
import okhttp3.Response;
import okhttp3.ResponseBody;

/**
 * Thin async client for the local `flip web` server. Every call is
 * fire-and-forget over OkHttp's own dispatcher thread pool -- callbacks are
 * NOT run on the Swing EDT, so callers must hop back via
 * SwingUtilities.invokeLater before touching UI state.
 */
public class FlipApiClient
{
	private static final long MAX_SAFE_INTEGER = (1L << 53) - 1;
	private static final int MAX_PARENT_UUID_BYTES = 128;
	private static final int MAX_ITEM_NAME_BYTES = 256;

	private final OkHttpClient httpClient;
	private final OkHttpClient authenticatedClient;
	private final Gson gson;
	private final FlipCopilotConfig config;

	@Inject
	public FlipApiClient(OkHttpClient httpClient, Gson gson, FlipCopilotConfig config)
	{
		this.httpClient = httpClient;
		if (httpClient == null)
		{
			// Test doubles override the network methods and have no transport.
			this.authenticatedClient = null;
		}
		else
		{
			Dispatcher authenticatedDispatcher = new Dispatcher();
			authenticatedDispatcher.setMaxRequestsPerHost(8);
			this.authenticatedClient = httpClient.newBuilder().dispatcher(authenticatedDispatcher)
				.cookieJar(CookieJar.NO_COOKIES).followRedirects(false).followSslRedirects(false).build();
		}
		this.gson = gson;
		this.config = config;
	}

	private String baseUrl()
	{
		return "http://" + config.serverHost() + ":" + config.serverPort();
	}

	public void fetchTaxConfig(TaxConfigCallback callback)
	{
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/tax-config")
			.build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					if (!r.isSuccessful() || body == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					callback.onSuccess(gson.fromJson(body.string(), TaxConfig.class));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
	}

	public void fetchLastBuyPrice(int itemId, LastBuyPriceCallback callback)
	{
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/last-buy/" + itemId)
			.build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					if (!r.isSuccessful() || body == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					callback.onSuccess(gson.fromJson(body.string(), LastBuyPrice.class));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
	}

	/**
	 * Fetches GET /api/recommendations -- the operator's whole re-sized
	 * portfolio, re-run fresh against the plugin's OWN session state on
	 * every call: its live coin count, its skip set, and the items it is
	 * already holding (a standing buy offer). The server sizes against the
	 * CALLER's numbers on every request rather than caching a figure of its
	 * own, and drops skipped/held items itself instead of the plugin hiding
	 * them after the fact.
	 *
	 * skip/holding are only added to the URL when non-empty -- an absent
	 * query parameter and an empty one mean the same thing server-side
	 * (parseIDSet), so there is no need to send "skip=" on every request.
	 *
	 * `horizon` is the round trip the shortlist is priced under, in minutes
	 * ({@link com.flipcopilot.ui.TradeHorizonTier}). It is optional on this
	 * endpoint -- absent means the server's own default tier -- but the plugin
	 * always sends it, so what the operator picked in the Sidebar and what the
	 * card shows can never disagree. A tier the server does not have
	 * configured comes back 422; the plugin does not guess a nearer one.
	 */
	public void fetchRecommendations(long gold, int horizonMinutes, Set<Integer> skip, Set<Integer> holding,
		Integer freeSlots, RecommendationsCallback callback)
	{
		HttpUrl.Builder urlBuilder = HttpUrl.parse(baseUrl() + "/api/recommendations").newBuilder()
			.addQueryParameter("gold", Long.toString(gold))
			.addQueryParameter("horizon", Integer.toString(horizonMinutes));
		if (!skip.isEmpty())
		{
			urlBuilder.addQueryParameter("skip", joinIds(skip));
		}
		if (!holding.isEmpty())
		{
			urlBuilder.addQueryParameter("holding", joinIds(holding));
		}
		if (freeSlots != null)
		{
			urlBuilder.addQueryParameter("slots", Integer.toString(freeSlots));
		}
		Request request = new Request.Builder().url(urlBuilder.build()).build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					if (!r.isSuccessful() || body == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					callback.onSuccess(gson.fromJson(body.string(), LiveShortlist.class));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
	}

	/** Comma-joins a set of item ids for the `skip`/`holding` query parameters -- order does not matter, the server only reads them as a set (parseIDSet). */
	private static String joinIds(Set<Integer> ids)
	{
		StringBuilder sb = new StringBuilder();
		for (Integer id : ids)
		{
			if (sb.length() > 0)
			{
				sb.append(',');
			}
			sb.append(id);
		}
		return sb.toString();
	}

	/**
	 * Fetches every FIFO-matched flip the server knows about, unfiltered.
	 * The Stats card slices these lots into its own time windows locally, so
	 * one call serves all six ranges and changing the range costs no request
	 * at all -- see {@link com.flipcopilot.ui.StatsLedger}.
	 */
	public void fetchFlips(FlipStatsCallback callback)
	{
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/flips")
			.build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					if (!r.isSuccessful() || body == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					callback.onSuccess(gson.fromJson(body.string(), FlipStats.class));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
	}

	/**
	 * No callback for a 404 (unknown item id) or 503 (server has no config
	 * loaded) -- both surface as onFailure.
	 *
	 * `horizon` is REQUIRED here, unlike on /api/recommendations: a quote with
	 * no stated round trip would be priced under whichever window the server
	 * happened to default to, and the caller would never know. Omit it and the
	 * server answers 422, which also surfaces as onFailure.
	 */
	public void fetchQuote(int itemId, int horizonMinutes, ItemQuoteCallback callback)
	{
		HttpUrl url = HttpUrl.parse(baseUrl() + "/api/quote/" + itemId).newBuilder()
			.addQueryParameter("horizon", Integer.toString(horizonMinutes))
			.build();
		Request request = new Request.Builder()
			.url(url)
			.build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					if (!r.isSuccessful() || body == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					callback.onSuccess(gson.fromJson(body.string(), ItemQuote.class));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
	}

	/**
	 * Sends one durable, cross-offer observation batch. The response is the
	 * outbox commit acknowledgement, so a missing body, malformed JSON,
	 * mismatched batch ID, or missing response list is a transport failure:
	 * callers must retain every event and retry it later.
	 */
	public void pushOfferObservations(OfferObservation.Batch batch, PushOfferObservationsCallback callback)
	{
		RequestBody body = RequestBody.create(MediaType.get("application/json; charset=utf-8"), gson.toJson(batch));
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/offer-observations")
			.post(body)
			.build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody responseBody = r.body())
				{
					if (!r.isSuccessful() || responseBody == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					OfferObservation.BatchResponse parsed = gson.fromJson(responseBody.string(), OfferObservation.BatchResponse.class);
					if (parsed == null || !batch.batchId.equals(parsed.batchId)
						|| parsed.acknowledgedEventIds == null || parsed.rejectedEvents == null)
					{
						callback.onFailure(new IOException("Invalid observation acknowledgement"));
						return;
					}
					for (String eventId : parsed.acknowledgedEventIds)
					{
						if (eventId == null || eventId.isBlank())
						{
							callback.onFailure(new IOException("Invalid observation acknowledgement event ID"));
							return;
						}
					}
					for (OfferObservation.RejectedEvent rejected : parsed.rejectedEvents)
					{
						if (rejected == null || rejected.eventId == null || rejected.eventId.isBlank()
							|| rejected.reason == null || rejected.reason.isBlank())
						{
							callback.onFailure(new IOException("Invalid rejected observation acknowledgement"));
							return;
						}
					}
					callback.onSuccess(parsed);
				}
				catch (RuntimeException e)
				{
					callback.onFailure(new IOException("Unreadable observation acknowledgement", e));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
	}

	// -- Authenticated Plugin transport ---------------------------------------
	//
	// The methods below speak the bearer-authorized contracts (POST
	// /api/offers, POST /api/offer-observations, GET /api/slots, POST
	// /api/recommendations, GET /api/quote/{item_id}, POST /api/decisions). They are
	// separate from the loopback calls above on purpose: the running plugin
	// still talks to the unauthenticated localhost adapter for most calls;
	// with a Server address set, PersonalRecommendations calls the
	// recommendation and Decision methods below, PersonalQuotes the Quote one,
	// EvidenceDelivery POST /api/offer-observations, and SessionSlotReader
	// GET /api/slots.
	//
	// Every failure is an IOException, and a TransportException when the
	// server answered, so a caller can only ever retry: no failure path
	// carries an acknowledgement. Redirects are never followed -- a bearer
	// token must not be replayed to wherever a response points.

	/**
	 * POST /api/offer-observations in the authenticated grammar. The body is
	 * the queued events exactly as recorded (Parents with origin). A 200 is
	 * the commit acknowledgement; its body must be the exact documented
	 * shape, correlate to {@code batch} and classify each event at most once,
	 * or the whole response is a MALFORMED_RESPONSE failure and every event
	 * stays queued.
	 */
	public void pushOfferObservations(PluginCredential credential, OfferObservation.Batch batch,
		PushOfferObservationsCallback callback)
	{
		callAuthenticated(credential, "/api/offer-observations", gson.toJson(batch),
			body -> parseBatchResponse(batch, body), callback::onSuccess, callback::onFailure);
	}

	/** POST /api/offers: exactly {offers: Parent[]}; answers {accepted, unresolved} after commit. */
	public void pushOffers(PluginCredential credential, List<OfferObservation.ParentOffer> parents,
		PushOffersCallback callback)
	{
		OfferObservation.OfferUpload upload = new OfferObservation.OfferUpload();
		upload.offers = parents;
		callAuthenticated(credential, "/api/offers", gson.toJson(upload),
			this::parseOfferUploadResponse, callback::onSuccess, callback::onFailure);
	}

	/** GET /api/slots (no query, no body): the server's view of what occupies each of the eight slots. */
	public void fetchSlots(PluginCredential credential, SlotsCallback callback)
	{
		callAuthenticated(credential, "/api/slots", null,
			this::parseSlotsResponse, callback::onSuccess, callback::onFailure);
	}

	/**
	 * POST /api/recommendations: one Account's Recommendation, saved before it
	 * is sent. The body is exactly {@code poll.request()} and the
	 * Idempotency-Key header is exactly {@code poll.idempotencyKey()}, so a
	 * caller makes a new logical poll by building a new
	 * {@link RecommendationPoll} (a fresh key) and a transport retry by
	 * passing the same one again (the server then returns the stored answer).
	 *
	 * A 200 is the commit acknowledgement and must be the exact documented
	 * shape (and, when the poll named a horizon, that horizon). Failures are
	 * {@link TransportException}s: 403 SCOPE (the credential lacks
	 * recommendations:read), 409 CONFLICT (the key already answered different
	 * inputs; start a new poll), 429 RATE_LIMITED (Retry-After seconds;
	 * nothing was saved, so the same poll may be sent again then), 503
	 * UNAVAILABLE (no usable Market Snapshot yet; same) and any other status
	 * per {@link TransportException.Kind}.
	 */
	public void fetchRecommendations(PluginCredential credential, RecommendationPoll poll,
		RecommendationSetCallback callback)
	{
		RecommendationRequest request = poll.request();
		callAuthenticated(credential, "/api/recommendations", gson.toJson(request),
			Map.of("Idempotency-Key", poll.idempotencyKey()),
			body -> parseRecommendationSet(request, body), callback::onSuccess, callback::onFailure);
	}

	/**
	 * GET /api/quote/{item_id}: one Account's Quote for one item. {@code horizon}
	 * (a configured tier, in minutes), {@code gold}, {@code slots} and the
	 * complete {@code activeOffers} snapshot are all required by the server --
	 * a Quote priced under an unstated window, budget, Slot count or Offer set
	 * would be indistinguishable from a correct one -- so there is no overload
	 * that omits one.
	 *
	 * Beyond the recommendation failures: 404 NOT_FOUND is an item the server
	 * does not list, and 503 UNAVAILABLE is no usable Snapshot or an item
	 * whose history cannot be fetched right now.
	 */
	public void fetchQuote(PluginCredential credential, int itemId, int horizonMinutes, long gold, int slots, Collection<ActiveOffer> activeOffers,
		PersonalQuoteCallback callback)
	{
		if (itemId < 1 || horizonMinutes < 1 || gold < 0 || gold > RecommendationRequest.MAX_GOLD
			|| slots < 0 || slots > RecommendationRequest.MAX_SLOTS)
		{
			throw new IllegalArgumentException("a quote needs a positive item, a tier, gold >= 0 and slots 0-8");
		}
		String active = URLEncoder.encode(gson.toJson(ActiveOffer.snapshot(activeOffers)), StandardCharsets.UTF_8);
		callAuthenticated(credential,
			"/api/quote/" + itemId + "?horizon=" + horizonMinutes + "&gold=" + gold + "&slots=" + slots
				+ "&active_offers=" + active, null,
			Collections.emptyMap(), body -> parsePersonalQuote(itemId, body), callback::onSuccess, callback::onFailure);
	}

	/**
	 * GET /api/last-buy/{item_id}: the Account's own last buy price for one
	 * item (null when it has none). Needs trades:read. No query, no body.
	 */
	public void fetchLastBuyPrice(PluginCredential credential, int itemId, LastBuyPriceCallback callback)
	{
		if (itemId < 1)
		{
			throw new IllegalArgumentException("a last buy price needs a positive item");
		}
		callAuthenticated(credential, "/api/last-buy/" + itemId, null,
			body -> parseLastBuyPrice(itemId, body), callback::onSuccess, callback::onFailure);
	}

	/**
	 * GET /api/flips with no query: every realized lot of the Account, FIFO
	 * matched by the server. Needs trades:read. Lot times are Unix
	 * milliseconds; a lot with a missing or non-integer figure makes the whole
	 * response MALFORMED_RESPONSE rather than a card of guessed zeros.
	 */
	public void fetchFlips(PluginCredential credential, FlipStatsCallback callback)
	{
		callAuthenticated(credential, "/api/flips", null,
			this::parseFlips, callback::onSuccess, callback::onFailure);
	}

	/**
	 * GET /api/tax-config from {@code origin}, deliberately with no
	 * credential: the rules are public, so a connected session never offers
	 * its bearer for them.
	 */
	public void fetchTaxConfig(HttpUrl origin, TaxConfigCallback callback)
	{
		Request request = new Request.Builder()
			.url(origin.newBuilder().encodedPath("/api/tax-config").build())
			.header("Accept", "application/json")
			.build();
		authenticatedClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					if (!r.isSuccessful() || body == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					TaxConfig parsed = gson.fromJson(body.string(), TaxConfig.class);
					if (parsed == null)
					{
						callback.onFailure(new IOException("Empty tax config"));
						return;
					}
					callback.onSuccess(parsed);
				}
				catch (IOException | RuntimeException e)
				{
					callback.onFailure(e instanceof IOException ? (IOException) e : new IOException(e));
				}
			}
		});
	}

	/**
	 * POST /api/decisions: one accept or skip, idempotent per Account by
	 * {@code decision.decisionId()}. Send the same {@link DecisionSubmission}
	 * again to retry (the answer is then {@code recorded:false}); a changed
	 * payload under a used id is 409 CONFLICT. Needs decisions:write --
	 * recommendations:read alone is 403 SCOPE. 404 NOT_FOUND means no saved
	 * Suggestion has that recommendation_id and item_id for this Account.
	 */
	public void postDecision(PluginCredential credential, DecisionSubmission decision, DecisionAckCallback callback)
	{
		callAuthenticated(credential, "/api/decisions", gson.toJson(decision), Collections.emptyMap(),
			this::parseDecisionAck, callback::onSuccess, callback::onFailure);
	}

	private <T> void callAuthenticated(PluginCredential credential, String path, String jsonBody,
		Parser<T> parser, Consumer<T> succeed, Consumer<IOException> fail)
	{
		callAuthenticated(credential, path, jsonBody, Collections.emptyMap(), parser, succeed, fail);
	}

	private <T> void callAuthenticated(PluginCredential credential, String path, String jsonBody,
		Map<String, String> headers, Parser<T> parser, Consumer<T> succeed, Consumer<IOException> fail)
	{
		Request.Builder builder = new Request.Builder()
			.url(authenticatedUrl(credential, path))
			.header("Authorization", credential.authorization())
			.header("Accept", "application/json");
		headers.forEach(builder::header);
		if (jsonBody == null)
		{
			builder.get();
		}
		else
		{
			builder.post(RequestBody.create(MediaType.get("application/json; charset=utf-8"), jsonBody));
		}
		authenticatedClient.newCall(builder.build()).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				fail.accept(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody responseBody = r.body())
				{
					if (!r.isSuccessful())
					{
						fail.accept(statusFailure(r));
						return;
					}
					if (r.code() != 200 || responseBody == null)
					{
						fail.accept(new TransportException(TransportException.Kind.MALFORMED_RESPONSE,
							r.code(), -1, "Unexpected response: " + r.code()));
						return;
					}
					final T parsed;
					try
					{
						parsed = parser.parse(responseBody.string());
					}
					catch (TransportException e)
					{
						fail.accept(e);
						return;
					}
					catch (RuntimeException e)
					{
						fail.accept(new TransportException(TransportException.Kind.MALFORMED_RESPONSE,
							200, "Unreadable response", e));
						return;
					}
					succeed.accept(parsed);
				}
				catch (IOException e)
				{
					fail.accept(e);
				}
			}
		});
	}

	/** {@code path} may carry a ready-encoded {@code ?query}; PluginCredential.url takes a bare path. */
	private static HttpUrl authenticatedUrl(PluginCredential credential, String path)
	{
		int query = path.indexOf('?');
		if (query < 0)
		{
			return credential.url(path);
		}
		return credential.url(path.substring(0, query)).newBuilder().encodedQuery(path.substring(query + 1)).build();
	}

	/** Turns a 200 body into a response, or throws MALFORMED_RESPONSE. */
	private interface Parser<T>
	{
		T parse(String body) throws TransportException;
	}

	private static TransportException statusFailure(Response r)
	{
		int code = r.code();
		TransportException.Kind kind;
		if (code == 401)
		{
			kind = TransportException.Kind.AUTHENTICATION;
		}
		else if (code == 403)
		{
			kind = TransportException.Kind.SCOPE;
		}
		else if (code == 404)
		{
			kind = TransportException.Kind.NOT_FOUND;
		}
		else if (code == 409)
		{
			kind = TransportException.Kind.CONFLICT;
		}
		else if (code == 429)
		{
			kind = TransportException.Kind.RATE_LIMITED;
		}
		else if (code == 413 || code == 422)
		{
			kind = TransportException.Kind.REQUEST_REFUSED;
		}
		else if (code == 503)
		{
			kind = TransportException.Kind.UNAVAILABLE;
		}
		else if (code >= 500)
		{
			kind = TransportException.Kind.SERVER;
		}
		else
		{
			kind = TransportException.Kind.MALFORMED_RESPONSE;
		}
		long retryAfter = -1;
		String header = r.header("Retry-After");
		if (header != null)
		{
			try
			{
				retryAfter = Long.parseLong(header.trim());
				if (retryAfter < 0)
				{
					retryAfter = -1;
				}
			}
			catch (NumberFormatException ignored)
			{
				// An HTTP-date or garbage: report "none" rather than guess.
			}
		}
		return new TransportException(kind, code, retryAfter, errorCode(r), "Unexpected response: " + code);
	}

	/**
	 * The server's machine-readable {@code code} from its {"detail","code"}
	 * error body, or null when the body is absent or not that shape. Only a
	 * short, well-formed token is trusted; the human {@code detail} is never
	 * surfaced.
	 */
	private static String errorCode(Response r)
	{
		try
		{
			JsonObject body = new JsonParser().parse(r.peekBody(4096).string()).getAsJsonObject();
			String code = body.get("code").getAsString();
			return code.matches("[a-z][a-z0-9_]{0,63}") ? code : null;
		}
		catch (IOException | RuntimeException e)
		{
			return null;
		}
	}

	private OfferObservation.BatchResponse parseBatchResponse(OfferObservation.Batch batch, String body)
		throws TransportException
	{
		OfferObservation.BatchResponse parsed = gson.fromJson(body, OfferObservation.BatchResponse.class);
		if (parsed == null || batch.batchId == null || !batch.batchId.equals(parsed.batchId)
			|| parsed.acknowledgedEventIds == null || parsed.unresolvedEvents == null
			|| parsed.rejectedEvents == null)
		{
			throw malformed("Invalid observation acknowledgement");
		}
		Set<String> sent = new HashSet<>();
		for (OfferObservation.Event event : batch.observations)
		{
			sent.add(event.eventId);
		}
		Set<String> acknowledged = new HashSet<>();
		for (String eventId : parsed.acknowledgedEventIds)
		{
			if (eventId == null || eventId.isBlank() || !sent.contains(eventId) || !acknowledged.add(eventId))
			{
				throw malformed("Invalid observation acknowledgement event ID");
			}
		}
		Set<String> unresolved = new HashSet<>();
		for (OfferObservation.UnresolvedEvent event : parsed.unresolvedEvents)
		{
			// Unresolved events are a subset of the acknowledged ones: the
			// server retained them, so they leave the queue like any other ack.
			if (event == null || event.eventId == null || !acknowledged.contains(event.eventId)
				|| !unresolved.add(event.eventId) || event.reason == null || event.reason.isBlank())
			{
				throw malformed("Invalid unresolved observation acknowledgement");
			}
		}
		Set<String> rejected = new HashSet<>();
		for (OfferObservation.RejectedEvent event : parsed.rejectedEvents)
		{
			if (event == null || event.eventId == null || !sent.contains(event.eventId)
				|| acknowledged.contains(event.eventId) || !rejected.add(event.eventId)
				|| event.reason == null || event.reason.isBlank())
			{
				throw malformed("Invalid rejected observation acknowledgement");
			}
		}
		return parsed;
	}

	private OfferObservation.OfferUploadResponse parseOfferUploadResponse(String body) throws TransportException
	{
		OfferObservation.OfferUploadResponse parsed = gson.fromJson(body, OfferObservation.OfferUploadResponse.class);
		if (parsed == null || parsed.accepted == null || parsed.unresolved == null
			|| parsed.accepted < 0 || parsed.unresolved < 0)
		{
			throw malformed("Invalid offer upload response");
		}
		return parsed;
	}

	private OfferObservation.SlotsResponse parseSlotsResponse(String body) throws TransportException
	{
		JsonObject response = responseObject(body, "Invalid slots response");
		JsonElement rawSlots = required(response, "slots");
		if (!rawSlots.isJsonArray() || rawSlots.getAsJsonArray().size() != 8)
		{
			throw malformed("Invalid slots response");
		}
		for (int i = 0; i < 8; i++)
		{
			JsonElement rawEntry = rawSlots.getAsJsonArray().get(i);
			if (!rawEntry.isJsonObject())
			{
				throw malformed("Invalid slots response entry " + i);
			}
			JsonObject entry = rawEntry.getAsJsonObject();
			requireInt(entry, "slot");
			JsonElement rawOffers = required(entry, "offers");
			if (entry.get("slot").getAsInt() != i || !rawOffers.isJsonArray())
			{
				throw malformed("Invalid slots response entry " + i);
			}
			for (JsonElement rawParent : rawOffers.getAsJsonArray())
			{
				if (!rawParent.isJsonObject())
				{
					throw malformed("Invalid slots response Parent in slot " + i);
				}
				JsonObject parent = rawParent.getAsJsonObject();
				requireString(parent, "uuid");
				requireString(parent, "origin");
				requireInt(parent, "item_id");
				requireString(parent, "item_name");
				requireBoolean(parent, "is_buy");
				requireLong(parent, "price");
				requireInt(parent, "qty_filled");
				requireInt(parent, "qty_total");
				requireInt(parent, "slot");
				requireString(parent, "state");
				requireNullableLong(parent, "completed_at_ms");
				requireNullableLong(parent, "posted_at_ms");
				if (parent.has("spent"))
				{
					requireNullableLong(parent, "spent");
				}
			}
		}
		OfferObservation.SlotsResponse parsed = gson.fromJson(body, OfferObservation.SlotsResponse.class);
		for (int i = 0; i < parsed.slots.size(); i++)
		{
			OfferObservation.SlotOccupancy entry = parsed.slots.get(i);
			for (OfferObservation.ParentOffer parent : entry.offers)
			{
				boolean buyState = "BUYING".equals(parent.state) || "BOUGHT".equals(parent.state)
					|| "CANCELLED_BUY".equals(parent.state);
				boolean sellState = "SELLING".equals(parent.state) || "SOLD".equals(parent.state)
					|| "CANCELLED_SELL".equals(parent.state);
				if (parent.uuid.isBlank() || parent.uuid.getBytes(StandardCharsets.UTF_8).length > MAX_PARENT_UUID_BYTES
					|| parent.itemName.isEmpty()
					|| parent.itemName.getBytes(StandardCharsets.UTF_8).length > MAX_ITEM_NAME_BYTES
					|| !(OfferObservation.ORIGIN_POSTED.equals(parent.origin)
					|| OfferObservation.ORIGIN_ADOPTED.equals(parent.origin)
					|| OfferObservation.ORIGIN_IMPORTED.equals(parent.origin))
					|| parent.itemId <= 0 || parent.price < 0 || parent.price > MAX_SAFE_INTEGER
					|| parent.qtyTotal <= 0
					|| parent.qtyFilled < 0 || parent.qtyFilled > parent.qtyTotal
					|| parent.slot != i || !(parent.buy ? buyState : sellState)
					|| (parent.completedAtMs != null
						&& (parent.completedAtMs < 0 || parent.completedAtMs > MAX_SAFE_INTEGER))
					|| (parent.postedAtMs != null
						&& (parent.postedAtMs < 0 || parent.postedAtMs > MAX_SAFE_INTEGER))
					|| (parent.spent != null && (parent.spent < 0 || parent.spent > MAX_SAFE_INTEGER)))
				{
					throw malformed("Invalid slots response Parent in slot " + i);
				}
			}
		}
		return parsed;
	}

	private RecommendationSet parseRecommendationSet(RecommendationRequest request, String body)
		throws TransportException
	{
		validateRecommendationSet(responseObject(body, "Invalid recommendation response"));
		RecommendationSet parsed = gson.fromJson(body, RecommendationSet.class);
		if (parsed == null || !parsed.isComplete())
		{
			throw malformed("Invalid recommendation response");
		}
		if (request.horizonMinutes() != null && request.horizonMinutes() != parsed.getHorizonMinutes())
		{
			throw malformed("Recommendation priced under a different horizon than requested");
		}
		if (parsed.getRemainingSlots() < 0 || parsed.getRemainingSlots() > RecommendationRequest.MAX_SLOTS)
		{
			throw malformed("Invalid remaining_slots");
		}
		return parsed;
	}

	private LastBuyPrice parseLastBuyPrice(int itemId, String body) throws TransportException
	{
		JsonObject response = responseObject(body, "Invalid last buy response");
		requireLong(response, "item_id");
		requireNullableLong(response, "last_buy_price");
		LastBuyPrice parsed = gson.fromJson(body, LastBuyPrice.class);
		if (parsed == null || parsed.getItemId() != itemId)
		{
			throw malformed("Invalid last buy response");
		}
		return parsed;
	}

	private FlipStats parseFlips(String body) throws TransportException
	{
		JsonObject response = responseObject(body, "Invalid flips response");
		JsonElement items = required(response, "items");
		if (!items.isJsonArray())
		{
			throw malformed("Invalid flips items");
		}
		for (JsonElement item : items.getAsJsonArray())
		{
			if (!item.isJsonObject())
			{
				throw malformed("Invalid flips item");
			}
			JsonElement lots = required(item.getAsJsonObject(), "lots");
			if (!lots.isJsonArray())
			{
				throw malformed("Invalid flips lots");
			}
			for (JsonElement lot : lots.getAsJsonArray())
			{
				if (!lot.isJsonObject())
				{
					throw malformed("Invalid flips lot");
				}
				JsonObject fields = lot.getAsJsonObject();
				requireLong(fields, "sell_completed_at_ms");
				requireLong(fields, "profit");
				requireLong(fields, "buy_cost");
			}
		}
		FlipStats parsed = gson.fromJson(body, FlipStats.class);
		if (parsed == null)
		{
			throw malformed("Invalid flips response");
		}
		return parsed;
	}

	private PersonalQuote parsePersonalQuote(int itemId, String body) throws TransportException
	{
		validatePersonalQuote(responseObject(body, "Invalid quote response"));
		PersonalQuote parsed = gson.fromJson(body, PersonalQuote.class);
		if (parsed == null || !parsed.isComplete() || parsed.getItemId() != itemId)
		{
			throw malformed("Invalid quote response");
		}
		return parsed;
	}

	/**
	 * Gson maps an absent primitive to zero and an absent nullable field to
	 * null. Validate the wire shape before decoding so omission is never
	 * mistaken for a real recommendation value.
	 */
	private static void validateRecommendationSet(JsonObject response) throws TransportException
	{
		requireString(response, "user_id");
		requireLong(response, "recommendation_id");
		requireLong(response, "score_generated_at_ms");
		requireLong(response, "requested_at_ms");
		requireInt(response, "horizon_minutes");
		requireLong(response, "preferences_version");
		requireLong(response, "remaining_gold");
		requireInt(response, "remaining_slots");
		requireInt(response, "open_offers");
		validateRecommendationItems(response);
	}

	private static void validateRecommendationItems(JsonObject response) throws TransportException
	{
		JsonElement items = required(response, "items");
		if (!items.isJsonArray())
		{
			throw malformed("Invalid recommendation items");
		}
		for (JsonElement item : items.getAsJsonArray())
		{
			if (!item.isJsonObject())
			{
				throw malformed("Invalid recommendation item");
			}
			JsonObject object = item.getAsJsonObject();
			requireInt(object, "item_id");
			requireString(object, "name");
			requireInt(object, "buy");
			requireInt(object, "sell");
			requireInt(object, "qty");
			requireDouble(object, "net_unit");
			requireDouble(object, "e_profit");
			requireDouble(object, "score");
			requireNullableInt(object, "insta_buy");
			requireNullableInt(object, "insta_sell");
			requireNullableLong(object, "last_buy_price");
			requireNullableLong(object, "last_sell_price");
			requireInt(object, "full_qty");
			requireLong(object, "remaining_buy_limit");
		}
	}

	/** Every Quote member is present on the wire, including an explicit null plan. */
	private static void validatePersonalQuote(JsonObject quote) throws TransportException
	{
		requireString(quote, "user_id");
		requireLong(quote, "score_generated_at_ms");
		requireInt(quote, "item_id");
		requireString(quote, "name");
		requireNullableInt(quote, "buy");
		requireNullableInt(quote, "sell");
		requireNullableInt(quote, "qty");
		requireNullableDouble(quote, "net_unit");
		requireNullableDouble(quote, "e_profit");
		requireNullableDouble(quote, "score");
		requireNullableInt(quote, "full_qty");
		boolean hasPlan = !quote.get("buy").isJsonNull();
		for (String member : new String[] {"sell", "qty", "net_unit", "e_profit", "score", "full_qty"})
		{
			if (quote.get(member).isJsonNull() == hasPlan)
			{
				throw malformed("Invalid quote plan");
			}
		}
		requireBoolean(quote, "live_capped");
		JsonElement reasons = quote.get("capacity_reasons");
		if (reasons == null || !reasons.isJsonArray()) throw malformed("Invalid capacity_reasons");
		for (JsonElement reason : reasons.getAsJsonArray())
		{
			if (!reason.isJsonPrimitive() || !reason.getAsJsonPrimitive().isString()) throw malformed("Invalid capacity reason");
		}
		requireNullableString(quote, "rejected");
		requireNullableInt(quote, "insta_buy");
		requireNullableInt(quote, "insta_sell");
		requireNullableLong(quote, "last_buy_price");
		requireNullableLong(quote, "last_sell_price");
		requireLong(quote, "remaining_gold");
		requireInt(quote, "remaining_slots");
		requireInt(quote, "open_offers");
		requireLong(quote, "remaining_buy_limit");
	}

	private static JsonObject responseObject(String body, String message) throws TransportException
	{
		try
		{
			JsonElement parsed = new JsonParser().parse(body);
			if (parsed == null || !parsed.isJsonObject())
			{
				throw malformed(message);
			}
			return parsed.getAsJsonObject();
		}
		catch (RuntimeException e)
		{
			throw malformed(message);
		}
	}

	private static JsonElement required(JsonObject object, String member) throws TransportException
	{
		if (!object.has(member))
		{
			throw malformed("Missing " + member);
		}
		return object.get(member);
	}

	private static void requireString(JsonObject object, String member) throws TransportException
	{
		if (!isString(required(object, member)))
		{
			throw malformed("Invalid " + member);
		}
	}

	private static void requireNullableString(JsonObject object, String member) throws TransportException
	{
		JsonElement value = required(object, member);
		if (!value.isJsonNull() && !isString(value))
		{
			throw malformed("Invalid " + member);
		}
	}

	private static void requireBoolean(JsonObject object, String member) throws TransportException
	{
		JsonElement value = required(object, member);
		if (!value.isJsonPrimitive() || !value.getAsJsonPrimitive().isBoolean())
		{
			throw malformed("Invalid " + member);
		}
	}

	private static void requireInt(JsonObject object, String member) throws TransportException
	{
		if (!isWholeNumber(required(object, member), Integer.MIN_VALUE, Integer.MAX_VALUE))
		{
			throw malformed("Invalid " + member);
		}
	}

	private static void requireNullableInt(JsonObject object, String member) throws TransportException
	{
		JsonElement value = required(object, member);
		if (!value.isJsonNull() && !isWholeNumber(value, Integer.MIN_VALUE, Integer.MAX_VALUE))
		{
			throw malformed("Invalid " + member);
		}
	}

	private static void requireLong(JsonObject object, String member) throws TransportException
	{
		if (!isWholeNumber(required(object, member), Long.MIN_VALUE, Long.MAX_VALUE))
		{
			throw malformed("Invalid " + member);
		}
	}

	private static void requireNullableLong(JsonObject object, String member) throws TransportException
	{
		JsonElement value = required(object, member);
		if (!value.isJsonNull() && !isWholeNumber(value, Long.MIN_VALUE, Long.MAX_VALUE))
		{
			throw malformed("Invalid " + member);
		}
	}

	private static void requireDouble(JsonObject object, String member) throws TransportException
	{
		if (!isFiniteNumber(required(object, member)))
		{
			throw malformed("Invalid " + member);
		}
	}

	private static void requireNullableDouble(JsonObject object, String member) throws TransportException
	{
		JsonElement value = required(object, member);
		if (!value.isJsonNull() && !isFiniteNumber(value))
		{
			throw malformed("Invalid " + member);
		}
	}

	private static boolean isString(JsonElement value)
	{
		return value.isJsonPrimitive() && value.getAsJsonPrimitive().isString();
	}

	private static boolean isWholeNumber(JsonElement value, long minimum, long maximum)
	{
		if (!isNumber(value))
		{
			return false;
		}
		try
		{
			BigInteger number = new BigDecimal(value.getAsString()).toBigIntegerExact();
			return number.compareTo(BigInteger.valueOf(minimum)) >= 0
				&& number.compareTo(BigInteger.valueOf(maximum)) <= 0;
		}
		catch (NumberFormatException | ArithmeticException e)
		{
			return false;
		}
	}

	private static boolean isFiniteNumber(JsonElement value)
	{
		if (!isNumber(value))
		{
			return false;
		}
		try
		{
			return Double.isFinite(Double.parseDouble(value.getAsString()));
		}
		catch (NumberFormatException e)
		{
			return false;
		}
	}

	private static boolean isNumber(JsonElement value)
	{
		return value.isJsonPrimitive() && value.getAsJsonPrimitive().isNumber();
	}

	private DecisionAck parseDecisionAck(String body) throws TransportException
	{
		requireBoolean(responseObject(body, "Invalid decision response"), "recorded");
		DecisionAck parsed = gson.fromJson(body, DecisionAck.class);
		if (parsed == null || !parsed.isComplete())
		{
			throw malformed("Invalid decision response");
		}
		return parsed;
	}

	private static TransportException malformed(String message)
	{
		return new TransportException(TransportException.Kind.MALFORMED_RESPONSE, 200, -1, message);
	}

	public interface RecommendationSetCallback
	{
		void onSuccess(RecommendationSet recommendations);

		void onFailure(IOException e);
	}

	public interface PersonalQuoteCallback
	{
		void onSuccess(PersonalQuote quote);

		void onFailure(IOException e);
	}

	public interface DecisionAckCallback
	{
		void onSuccess(DecisionAck ack);

		void onFailure(IOException e);
	}

	public interface PushOffersCallback
	{
		void onSuccess(OfferObservation.OfferUploadResponse response);

		void onFailure(IOException e);
	}

	public interface SlotsCallback
	{
		void onSuccess(OfferObservation.SlotsResponse response);

		void onFailure(IOException e);
	}

	public interface TaxConfigCallback
	{
		void onSuccess(TaxConfig taxConfig);

		void onFailure(IOException e);
	}

	public interface LastBuyPriceCallback
	{
		void onSuccess(LastBuyPrice lastBuyPrice);

		void onFailure(IOException e);
	}

	public interface RecommendationsCallback
	{
		void onSuccess(LiveShortlist recommendations);

		void onFailure(IOException e);
	}

	public interface FlipStatsCallback
	{
		void onSuccess(FlipStats flipStats);

		void onFailure(IOException e);
	}

	public interface ItemQuoteCallback
	{
		void onSuccess(ItemQuote itemQuote);

		void onFailure(IOException e);
	}

	public interface PushOfferObservationsCallback
	{
		void onSuccess(OfferObservation.BatchResponse response);

		void onFailure(IOException e);
	}

	/**
	 * Posts one operator decision (accept/skip) to POST /api/decisions --
	 * Change 7 of plans/done/2026_08_22-recommendation-query-layer.md, "Record what the
	 * operator does". buy/sell/qty/netUnit must be the numbers that were
	 * actually on screen at the moment of the choice (see
	 * RecommendationSession.PendingDecision, which resolves them), not
	 * numbers re-fetched afterward -- the whole point of this endpoint is to
	 * record what the operator actually saw. Fire-and-forget like every
	 * other call in this class: the caller (DecisionReporter) only ever logs
	 * a failure, it never blocks or retries, so a server hiccup here can
	 * never stall the recommendations panel.
	 */
	public void postDecision(long runId, int itemId, String action, int buy, int sell, int qty, double netUnit, PostDecisionCallback callback)
	{
		RequestBody body = RequestBody.create(
			MediaType.get("application/json; charset=utf-8"), gson.toJson(new DecisionRequest(runId, itemId, action, buy, sell, qty, netUnit, UUID.randomUUID().toString())));
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/decisions")
			.post(body)
			.build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody ignored = r.body())
				{
					if (!r.isSuccessful())
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					callback.onSuccess();
				}
			}
		});
	}

	public interface PostDecisionCallback
	{
		void onSuccess();

		void onFailure(IOException e);
	}

	/** The Gson-serialized body shape POST /api/decisions expects (internal/tradelog/web/decisions.go's handleDecisions). */
	private static final class DecisionRequest
	{
		@SerializedName("run_id")
		final long runId;
		@SerializedName("item_id")
		final int itemId;
		final String action;
		final int buy;
		final int sell;
		final int qty;
		@SerializedName("net_unit")
		final double netUnit;
		@SerializedName("decision_id")
		final String decisionId;

		DecisionRequest(long runId, int itemId, String action, int buy, int sell, int qty, double netUnit, String decisionId)
		{
			this.runId = runId;
			this.itemId = itemId;
			this.action = action;
			this.buy = buy;
			this.sell = sell;
			this.qty = qty;
			this.netUnit = netUnit;
			this.decisionId = decisionId;
		}
	}
}
