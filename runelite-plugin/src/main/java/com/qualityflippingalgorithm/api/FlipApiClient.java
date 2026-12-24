package com.qualityflippingalgorithm.api;

import com.qualityflippingalgorithm.offers.OfferObservation;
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
import java.util.concurrent.ConcurrentHashMap;
import java.util.function.Consumer;
import javax.annotation.Nullable;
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
 * Thin async client for the `flip web` server. Every call is
 * fire-and-forget over OkHttp's own dispatcher thread pool -- callbacks are
 * NOT run on the Swing EDT, so callers must hop back via
 * SwingUtilities.invokeLater before touching UI state.
 */
public class FlipApiClient
{
	private static final long MAX_SAFE_INTEGER = (1L << 53) - 1;
	private static final int MAX_PARENT_UUID_BYTES = 128;
	private static final int MAX_ITEM_NAME_BYTES = 256;

	private final OkHttpClient authenticatedClient;
	private final Gson gson;
	private volatile DetectedCharacter detected;
	private final Set<Call> personalReads = ConcurrentHashMap.newKeySet();

	/** Stop transport work for a retired game context; callers still reject a response that raced cancellation. */
	public void cancelPendingPersonalReads()
	{
		for (Call call : personalReads)
		{
			call.cancel();
		}
	}

	/**
	 * The Character every later Portfolio request is sent under, until
	 * {@link #clearDetectedCharacter}. Held in memory only, never with the bearer.
	 */
	public void setDetectedCharacter(DetectedCharacter character)
	{
		if (character == null)
		{
			throw new IllegalArgumentException("a detected Character is required");
		}
		detected = character;
	}

	/** From now on no Portfolio request is sent until a Character is detected again. */
	public void clearDetectedCharacter()
	{
		detected = null;
	}

	/** The Character Portfolio requests go under now; null while detection has not resolved one. */
	public DetectedCharacter detectedCharacter()
	{
		return detected;
	}

	@Inject
	public FlipApiClient(OkHttpClient httpClient, Gson gson)
	{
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
	}

	// -- Authenticated Plugin transport ---------------------------------------
	//
	// Every method here sends a bearer credential except fetchTaxConfig,
	// whose rules are public. There is no unauthenticated transport. Each
	// method's doc names its route.
	//
	// Every failure is an IOException, and a TransportException when the
	// server answered, so a caller can only ever retry: no failure path
	// carries an acknowledgement. Redirects are never followed -- a bearer
	// token must not be replayed to wherever a response points.
	//
	// Portfolio routes go under /api/characters/{character_id}: the detected
	// Character, or for Offer evidence the Character it was recorded for.
	// Until detection resolves one nothing is sent, and a 200 whose
	// character_id is not the requested one is MALFORMED_RESPONSE, so an
	// answer about another Character's Portfolio is never applied.

	/**
	 * POST .../offer-observations under {@code characterId}, the Character the
	 * events were recorded for (their partition's), whichever Character is
	 * detected now. The body is the queued events exactly as recorded (Parents
	 * with origin). A 200 is the commit acknowledgement; its body must name
	 * {@code characterId}, be the exact documented shape, correlate to {@code
	 * batch} and classify each event at most once, or the whole response is a
	 * MALFORMED_RESPONSE failure and every event stays queued.
	 */
	public void pushOfferObservations(PluginCredential credential, String characterId,
		OfferObservation.Batch batch, PushOfferObservationsCallback callback)
	{
		// The identifier becomes a path segment, so anything that would need
		// escaping is refused rather than encoded.
		if (characterId == null || !characterId.matches("[A-Za-z0-9_-]+"))
		{
			throw new IllegalArgumentException("Offer evidence goes only to the Character it was recorded for");
		}
		callPortfolio(credential, characterId, "/offer-observations", gson.toJson(batch), Collections.emptyMap(),
			body -> parseBatchResponse(batch, body), callback::onSuccess, callback::onFailure);
	}

	/** POST .../offers: exactly {offers: Parent[]}; answers {accepted, unresolved} after commit. */
	public void pushOffers(PluginCredential credential, List<OfferObservation.ParentOffer> parents,
		PushOffersCallback callback)
	{
		OfferObservation.OfferUpload upload = new OfferObservation.OfferUpload();
		upload.offers = parents;
		callPortfolio(credential, "/offers", gson.toJson(upload),
			this::parseOfferUploadResponse, callback::onSuccess, callback::onFailure);
	}

	/** GET .../slots (no query, no body): the server's view of what occupies each of the eight slots. */
	public void fetchSlots(PluginCredential credential, SlotsCallback callback)
	{
		callPortfolio(credential, "/slots", null,
			this::parseSlotsResponse, callback::onSuccess, callback::onFailure);
	}

	/**
	 * POST .../recommendations: one Character's Recommendation, saved before it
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
		callPortfolio(credential, detected, "/recommendations", gson.toJson(request),
			Map.of("Idempotency-Key", poll.idempotencyKey()),
			body -> parseRecommendationSet(request, body), callback::onSuccess, callback::onFailure);
	}

	public enum QuoteProblem
	{
		INVALID_ITEM, INVALID_HORIZON, INVALID_GOLD, INVALID_SLOTS
	}

	/** First input that prevents {@link #fetchQuote}, safe to log without its value. */
	@Nullable
	public static QuoteProblem quoteProblem(int itemId, int horizonMinutes, long gold, int slots)
	{
		if (itemId < 1) return QuoteProblem.INVALID_ITEM;
		if (horizonMinutes < 1) return QuoteProblem.INVALID_HORIZON;
		if (gold < 0 || gold > RecommendationRequest.MAX_GOLD) return QuoteProblem.INVALID_GOLD;
		if (slots < 0 || slots > RecommendationRequest.MAX_SLOTS) return QuoteProblem.INVALID_SLOTS;
		return null;
	}

	/** Whether {@link #fetchQuote} would send these, so a caller can refuse one without a call. */
	public static boolean quoteAskable(int itemId, int horizonMinutes, long gold, int slots)
	{
		return quoteProblem(itemId, horizonMinutes, gold, slots) == null;
	}

	/**
	 * GET .../quote/{item_id}: one Character's Quote for one item. {@code horizon}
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
		fetchQuote(credential, itemId, horizonMinutes, gold, slots, activeOffers, "member", false, callback);
	}

	public void fetchQuote(PluginCredential credential, int itemId, int horizonMinutes, long gold, int slots, Collection<ActiveOffer> activeOffers,
		String membership, boolean f2pWorld, PersonalQuoteCallback callback)
	{
		if (!quoteAskable(itemId, horizonMinutes, gold, slots))
		{
			throw new IllegalArgumentException("a quote needs a positive item, a tier, gold >= 0 and slots 0-8");
		}
		String active = URLEncoder.encode(gson.toJson(ActiveOffer.snapshot(activeOffers)), StandardCharsets.UTF_8);
		callPortfolio(credential, detected,
			"/quote/" + itemId + "?horizon=" + horizonMinutes + "&gold=" + gold + "&slots=" + slots
				+ "&active_offers=" + active + "&membership=" + membership + "&f2p_world=" + f2pWorld, null,
			Collections.emptyMap(), body -> parsePersonalQuote(itemId, body), callback::onSuccess, callback::onFailure);
	}

	/**
	 * GET .../last-buy/{item_id}: the Character's own last buy price for one
	 * item (null when it has none). Needs trades:read. No query, no body.
	 */
	public void fetchLastBuyPrice(PluginCredential credential, int itemId, LastBuyPriceCallback callback)
	{
		if (itemId < 1)
		{
			throw new IllegalArgumentException("a last buy price needs a positive item");
		}
		callPortfolio(credential, "/last-buy/" + itemId, null,
			body -> parseLastBuyPrice(itemId, body), callback::onSuccess, callback::onFailure);
	}

	/**
	 * GET .../flips with no query: every realized lot of the Character, FIFO
	 * matched by the server. Needs trades:read. Lot times are Unix
	 * milliseconds; a lot with a missing or non-integer figure makes the whole
	 * response MALFORMED_RESPONSE rather than a card of guessed zeros.
	 */
	public void fetchFlips(PluginCredential credential, FlipStatsCallback callback)
	{
		callPortfolio(credential, "/flips", null,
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
		callPortfolio(credential, detected, "/decisions", gson.toJson(decision), Collections.emptyMap(),
			this::parseDecisionAck, callback::onSuccess, callback::onFailure);
	}

	/**
	 * POST /api/character-detections: resolves the logged-in Character inside
	 * the bearer's Account. Any live Plugin session may call it; no scope is
	 * needed. {@code display_name} is sent as null when no name is readable,
	 * which the strict server requires rather than an omitted member.
	 */
	public void detectCharacter(PluginCredential credential, CharacterDetectionRequest request,
		CharacterDetectionCallback callback)
	{
		callAuthenticated(credential, "/api/character-detections", gson.newBuilder().serializeNulls().create().toJson(request),
			Collections.emptyMap(), this::parseCharacterDetection, callback::onSuccess, callback::onFailure);
	}

	/**
	 * POST .../billing-contexts under {@code characterId}, the Character this
	 * window shows: the website path that opens billing for it, through an
	 * opaque context the server stored. The bearer never leaves this client;
	 * only the path goes to the Browser. A path that is not the billing page
	 * on the connected origin is MALFORMED_RESPONSE.
	 */
	public void openBillingContext(PluginCredential credential, String characterId, BillingContextCallback callback)
	{
		if (characterId == null || !characterId.matches("[A-Za-z0-9_-]+"))
		{
			throw new IllegalArgumentException("billing opens only for a detected Character");
		}
		callPortfolio(credential, characterId, "/billing-contexts", "", Collections.emptyMap(),
			this::parseBillingContext, callback::onSuccess, callback::onFailure);
	}

	private <T> void callPortfolio(PluginCredential credential, String suffix, String jsonBody,
		Parser<T> parser, Consumer<T> succeed, Consumer<IOException> fail)
	{
		callPortfolio(credential, detected, suffix, jsonBody, Collections.emptyMap(), parser, succeed, fail);
	}

	/** {@code suffix} is what follows /api/characters/{character_id}, such as "/slots". */
	private <T> void callPortfolio(PluginCredential credential, DetectedCharacter character, String suffix,
		String jsonBody, Map<String, String> headers, Parser<T> parser, Consumer<T> succeed, Consumer<IOException> fail)
	{
		if (character == null)
		{
			fail.accept(new IOException("No Character is detected yet"));
			return;
		}
		callPortfolio(credential, character.characterId(), suffix, jsonBody, headers, parser, succeed, fail);
	}

	private <T> void callPortfolio(PluginCredential credential, String characterId, String suffix,
		String jsonBody, Map<String, String> headers, Parser<T> parser, Consumer<T> succeed, Consumer<IOException> fail)
	{
		callAuthenticated(credential, "/api/characters/" + characterId + suffix, jsonBody, headers,
			body -> {
				requireCharacter(characterId, body);
				return parser.parse(body);
			}, succeed, fail);
	}

	private static void requireCharacter(String characterId, String body) throws TransportException
	{
		JsonObject response = responseObject(body, "Invalid Portfolio response");
		requireString(response, "character_id");
		if (!characterId.equals(response.get("character_id").getAsString()))
		{
			throw malformed("Portfolio response belongs to another Character");
		}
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
		else if (jsonBody.isEmpty())
		{
			builder.post(RequestBody.create(null, new byte[0]));
		}
		else
		{
			builder.post(RequestBody.create(MediaType.get("application/json; charset=utf-8"), jsonBody));
		}
		boolean personalRead = jsonBody == null || path.endsWith("/recommendations")
			|| path.equals("/api/character-detections");
		Call pending = authenticatedClient.newCall(builder.build());
		if (personalRead)
		{
			personalReads.add(pending);
		}
		pending.enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				personalReads.remove(call);
				fail.accept(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				personalReads.remove(call);
				try (Response r = response; ResponseBody responseBody = r.body())
				{
					if (!r.isSuccessful())
					{
						fail.accept(statusFailure(r, gson));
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

	private static TransportException statusFailure(Response r, Gson gson)
	{
		int code = r.code();
		if (code == 403 && "character_inactive".equals(errorCode(r)))
		{
			CharacterDetection.Character character = inactiveCharacter(r, gson);
			if (character != null)
			{
				return new TransportException(character);
			}
		}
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

	/**
	 * The Character a character_inactive refusal names, when it is a whole
	 * inactive Character; null otherwise, which leaves the refusal a plain
	 * {@link TransportException.Kind#SCOPE} one.
	 */
	@Nullable
	private static CharacterDetection.Character inactiveCharacter(Response r, Gson gson)
	{
		try
		{
			JsonObject body = new JsonParser().parse(r.peekBody(16_384).string()).getAsJsonObject();
			JsonObject c = body.getAsJsonObject("character");
			requireString(c, "character_id");
			requireString(c, "display_label");
			requireString(c, "access");
			requireLong(c, "slot_capacity");
			CharacterDetection.Character character = gson.fromJson(c, CharacterDetection.Character.class);
			CharacterAccess access = character.currentAccess();
			return access != null && access.inactive() ? character : null;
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
				requireInt(fields, "item_id");
				requireString(fields, "item_name");
				requireLong(fields, "qty");
				requireLong(fields, "buy_price");
				requireLong(fields, "sell_price");
				requireNullableLong(fields, "buy_completed_at_ms");
				requireLong(fields, "tax");
				requireLong(fields, "sell_completed_at_ms");
				requireLong(fields, "profit");
				requireLong(fields, "buy_cost");
			}
		}
		// Older servers omit the array. Keep the realized lots available,
		// but never treat missing evidence as a confirmed empty Holding.
		if (response.has("held_buys"))
		{
			JsonElement held = response.get("held_buys");
			if (!held.isJsonArray())
			{
				throw malformed("Invalid held purchases");
			}
			for (JsonElement purchase : held.getAsJsonArray())
			{
				if (!purchase.isJsonObject())
				{
					throw malformed("Invalid held purchase");
				}
				JsonObject fields = purchase.getAsJsonObject();
				requireInt(fields, "item_id");
				requireString(fields, "item_name");
				requireLong(fields, "bought");
				requireLong(fields, "remaining");
				requireNullableLong(fields, "cost");
				requireNullableLong(fields, "bought_at_ms");
				long remaining = fields.get("remaining").getAsLong();
				if (remaining <= 0 || remaining > fields.get("bought").getAsLong()
					|| (!fields.get("cost").isJsonNull() && fields.get("cost").getAsLong() < 0))
				{
					throw malformed("Invalid held quantity or cost");
				}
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
		requireLong(response, "remaining_gold");
		requireInt(response, "remaining_slots");
		requireInt(response, "open_offers");
		validateRecommendationItems(response);
		JsonElement guidance = response.get("sell_guidance");
		if (guidance != null)
		{
			if (!guidance.isJsonArray())
			{
				throw malformed("Invalid sell guidance");
			}
			for (JsonElement entry : guidance.getAsJsonArray())
			{
				validateSellGuidance(entry);
			}
		}
	}

	private static boolean exhausted(JsonObject response)
	{
		JsonElement decision = response.get("access_decision");
		if (decision == null || !decision.isJsonObject())
		{
			return false;
		}
		JsonElement state = decision.getAsJsonObject().get("state");
		return state != null && state.isJsonPrimitive() && AccessDecision.FREE_EXHAUSTED.equals(state.getAsString());
	}

	private static void validateSellGuidance(JsonElement entry) throws TransportException
	{
		if (!entry.isJsonObject())
		{
			throw malformed("Invalid sell guidance");
		}
		JsonObject object = entry.getAsJsonObject();
		requireInt(object, "item_id");
		requireString(object, "name");
		requireLong(object, "units");
		requireInt(object, "active_buy_offers");
		requireNullableInt(object, "sell");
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
			requireDouble(object, "slot_hours");
			requireDouble(object, "expected_bought");
			requireDouble(object, "expected_sold");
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
		requireBoolean(quote, "live_capped");
		JsonElement reasons = quote.get("capacity_reasons");
		if (reasons == null || !reasons.isJsonArray()) throw malformed("Invalid capacity_reasons");
		for (JsonElement reason : reasons.getAsJsonArray())
		{
			if (!reason.isJsonPrimitive() || !reason.getAsJsonPrimitive().isString()) throw malformed("Invalid capacity reason");
		}
		JsonElement guidance = quote.get("sell_guidance");
		if (guidance != null && !guidance.isJsonNull())
		{
			validateSellGuidance(guidance);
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
		validateQuoteVariant(quote);
	}

	/**
	 * A Quote is exactly one of the server's variants (quote_api.go's
	 * {@code checkVariant}). Sell-only, for an exhausted Character: no buy
	 * plan, rejection, insta_buy, capacity reason or buy limit, and sell and
	 * insta_sell only beside sell guidance that carries the same sell price.
	 * No proposal: every plan member null and not live_capped. A proposal:
	 * every plan member present, 0 <= qty <= full_qty, live_capped exactly when
	 * qty differs from full_qty, and zero e_profit and score at zero qty. Only
	 * the sell-only variant has sell guidance; a proposal may name a rejection.
	 */
	private static void validateQuoteVariant(JsonObject quote) throws TransportException
	{
		boolean liveCapped = quote.get("live_capped").getAsBoolean();
		boolean hasGuidance = quote.has("sell_guidance") && !quote.get("sell_guidance").isJsonNull();
		if (exhausted(quote))
		{
			for (String member : new String[] {"buy", "qty", "net_unit", "e_profit", "score", "full_qty", "rejected", "insta_buy"})
			{
				if (!quote.get(member).isJsonNull())
				{
					throw malformed("Invalid quote plan");
				}
			}
			if (liveCapped || quote.getAsJsonArray("capacity_reasons").size() != 0
				|| quote.get("remaining_buy_limit").getAsLong() != 0)
			{
				throw malformed("Invalid quote plan");
			}
			if (!hasGuidance && (!quote.get("sell").isJsonNull() || !quote.get("insta_sell").isJsonNull()))
			{
				throw malformed("Invalid quote plan");
			}
			if (hasGuidance && !quote.get("sell").equals(quote.getAsJsonObject("sell_guidance").get("sell")))
			{
				throw malformed("Invalid quote plan");
			}
			return;
		}
		if (hasGuidance)
		{
			throw malformed("Invalid quote plan");
		}
		int present = 0;
		String[] plan = {"buy", "sell", "qty", "net_unit", "e_profit", "score", "full_qty"};
		for (String member : plan)
		{
			if (!quote.get(member).isJsonNull())
			{
				present++;
			}
		}
		if (present == 0)
		{
			if (liveCapped)
			{
				throw malformed("Invalid quote plan");
			}
			return;
		}
		if (present != plan.length)
		{
			throw malformed("Invalid quote plan");
		}
		long qty = quote.get("qty").getAsLong();
		long fullQty = quote.get("full_qty").getAsLong();
		if (qty < 0 || qty > fullQty || liveCapped != (qty != fullQty)
			|| (qty == 0 && (quote.get("e_profit").getAsDouble() != 0 || quote.get("score").getAsDouble() != 0)))
		{
			throw malformed("Invalid quote plan");
		}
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

	private CharacterDetection parseCharacterDetection(String body) throws TransportException
	{
		JsonObject response = responseObject(body, "Invalid character detection response");
		requireString(response, "outcome");
		requireNullableString(response, "connection_handle");
		requireNullableString(response, "website_path");
		String outcome = response.get("outcome").getAsString();
		JsonElement character = required(response, "character");
		boolean confirmation = CharacterDetection.CONFIRMATION_NEEDED.equals(outcome);
		if (!confirmation && !CharacterDetection.ASSIGNED.equals(outcome) && !CharacterDetection.INACTIVE.equals(outcome))
		{
			throw malformed("Invalid outcome");
		}
		if (confirmation != character.isJsonNull() || (!character.isJsonNull() && !character.isJsonObject()))
		{
			throw malformed("Invalid character");
		}
		if (confirmation == response.get("connection_handle").isJsonNull()
			|| (confirmation && response.get("website_path").isJsonNull()))
		{
			throw malformed("Invalid connection");
		}
		if (!character.isJsonNull())
		{
			JsonObject c = character.getAsJsonObject();
			requireString(c, "character_id");
			requireString(c, "display_label");
			requireBoolean(c, "is_primary");
			requireLong(c, "linked_at_ms");
			requireString(c, "membership");
			requireNullableLong(c, "membership_observed_at_ms");
			requireString(c, "access");
			requireNullableString(c, "slot_kind");
			requireLong(c, "slot_capacity");
		}
		CharacterDetection parsed = gson.fromJson(body, CharacterDetection.class);
		if (parsed == null || (parsed.websitePath() != null && !sameOriginPath(parsed.websitePath())))
		{
			throw malformed("Invalid website_path");
		}
		return parsed;
	}

	private String parseBillingContext(String body) throws TransportException
	{
		JsonObject response = responseObject(body, "Invalid billing context response");
		requireString(response, "website_path");
		String path = response.get("website_path").getAsString();
		if (!sameOriginPath(path) || !path.startsWith("/billing?"))
		{
			throw malformed("Invalid website_path");
		}
		return path;
	}

	/** A path on the connected origin: never absolute, protocol-relative or backslashed. */
	private static boolean sameOriginPath(String path)
	{
		return path.startsWith("/") && !path.startsWith("//") && path.indexOf('\\') < 0;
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

	public interface FlipStatsCallback
	{
		void onSuccess(FlipStats flipStats);

		void onFailure(IOException e);
	}

	/** Receives the website path that opens billing for the Character. */
	public interface BillingContextCallback
	{
		void onSuccess(String websitePath);

		void onFailure(IOException e);
	}

	public interface CharacterDetectionCallback
	{
		void onSuccess(CharacterDetection detection);

		void onFailure(IOException e);
	}

	public interface PushOfferObservationsCallback
	{
		void onSuccess(OfferObservation.BatchResponse response);

		void onFailure(IOException e);
	}
}
