package com.qualityflippingalgorithm.api;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertTrue;

import com.google.gson.Gson;
import com.google.gson.JsonArray;
import com.google.gson.JsonElement;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import com.google.gson.JsonPrimitive;
import com.google.gson.annotations.SerializedName;
import java.io.IOException;
import java.lang.reflect.Field;
import java.lang.reflect.Modifier;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;
import java.util.Set;
import java.util.TreeSet;
import javax.annotation.Nullable;
import org.junit.Test;

/**
 * The Plugin half of the DTO guard for the authenticated recommendation,
 * Quote and Decision contracts. The golden bodies in src/test/resources/
 * contract are what the compiled server is compared against
 * (e2e/cli_web_plugin_dto_contract_test.go), so here each DTO is held to the
 * same bodies:
 *
 * <ul>
 * <li>it declares exactly the members the body has -- a member the DTO does
 * not declare is one the Plugin silently drops, and one the body lacks is one
 * the Plugin would read as zero;</li>
 * <li>each member's Java type holds the JSON type the fixtures show (a whole
 * number for an integer type, any number for a double);</li>
 * <li>a member that is null in any fixture is {@code @Nullable} here, and a
 * primitive is never one the server can null (Gson would read it as zero).</li>
 * </ul>
 *
 * Gson's reading of the fixtures is exercised by the transport tests; this
 * test is about the declarations the reading depends on.
 */
public class PluginDtoContractTest
{
	@Test
	public void outstandingPurchasesUseTheScopedFlipsContract() throws Exception
	{
		JsonObject body = fixtureObject("flips-response.json");
		List<JsonObject> purchases = new ArrayList<>();
		body.getAsJsonArray("held_buys").forEach(entry -> purchases.add(entry.getAsJsonObject()));
		assertDeclares(HeldBuy.class, purchases);
		HeldBuy buy = new Gson().fromJson(body, FlipStats.class).getHeldBuys().get(0);
		assertEquals(554, buy.itemId());
		assertEquals(1600, buy.bought());
		assertEquals(600, buy.remaining());
		assertEquals(Long.valueOf(2400), buy.cost());
		assertEquals(Long.valueOf(1_787_273_100_000L), buy.boughtAtMs());
	}

	@Test
	public void recommendationSetDeclaresExactlyTheServedResponse() throws Exception
	{
		JsonObject body = fixtureObject("recommendation-response.json");
		JsonObject exhausted = fixtureObject("recommendation-response-exhausted.json");
		assertDeclares(RecommendationSet.class, List.of(body, exhausted));
		assertDeclares(AccessDecision.class, List.of(body.getAsJsonObject("access_decision"),
			exhausted.getAsJsonObject("access_decision")));
		List<JsonObject> guidance = new ArrayList<>();
		exhausted.getAsJsonArray("sell_guidance").forEach(entry -> guidance.add(entry.getAsJsonObject()));
		guidance.add(fixtureObject("quote-response-exhausted.json").getAsJsonObject("sell_guidance"));
		assertTrue("the fixtures must show a nullable sell price", guidance.size() >= 2);
		assertDeclares(SellGuidance.class, guidance);
		assertDeclares(AccessDecision.Allowance.class, List.of(body.getAsJsonObject("allowance"),
			fixtureObject("character-detection-response.json").getAsJsonObject("character").getAsJsonObject("allowance")));

		JsonArray items = body.getAsJsonArray("items");
		List<JsonObject> rows = new ArrayList<>();
		items.forEach(item -> rows.add(item.getAsJsonObject()));
		assertTrue("the fixture must show a nullable row", rows.size() >= 2);
		assertDeclares(ShortlistItem.class, rows);
	}

	@Test
	public void personalQuoteDeclaresExactlyTheServedResponseInEveryVariant() throws Exception
	{
		assertDeclares(PersonalQuote.class, List.of(fixtureObject("quote-response.json"),
			fixtureObject("quote-response-no-plan.json"), fixtureObject("quote-response-exhausted.json"),
			fixtureObject("quote-response-capped-zero.json"), fixtureObject("quote-response-full.json")));
		assertDeclares(AccessDecision.class,
			List.of(fixtureObject("quote-response.json").getAsJsonObject("access_decision"),
				fixtureObject("quote-response-no-plan.json").getAsJsonObject("access_decision")));
		assertDeclares(AccessDecision.Allowance.class,
			List.of(fixtureObject("quote-response.json").getAsJsonObject("allowance")));
	}

	@Test
	public void decisionAckDeclaresExactlyTheServedResponse() throws Exception
	{
		assertDeclares(DecisionAck.class, List.of(fixtureObject("decision-response.json")));
	}

	@Test
	public void characterDetectionDeclaresExactlyTheServedResponseInEveryOutcome() throws Exception
	{
		List<JsonObject> bodies = List.of(fixtureObject("character-detection-response.json"),
			fixtureObject("character-detection-response-inactive.json"),
			fixtureObject("character-detection-response-cooldown.json"),
			fixtureObject("character-detection-response-confirmation.json"));
		assertDeclares(CharacterDetection.class, bodies);

		List<JsonObject> characters = new ArrayList<>();
		for (JsonObject body : bodies)
		{
			if (body.get("character").isJsonObject())
			{
				characters.add(body.getAsJsonObject("character"));
			}
		}
		assertTrue("the fixtures must show an assigned, an inactive and a cooling-down Character", characters.size() == 3);
		// An advice route's inactive refusal carries the same Character, with a billing notice.
		characters.add(fixtureObject("character-inactive-response.json").getAsJsonObject("character"));
		assertDeclares(CharacterDetection.Character.class, characters);
		List<JsonObject> decisions = new ArrayList<>();
		characters.forEach(character -> decisions.add(character.getAsJsonObject("access_decision")));
		assertDeclares(AccessDecision.class, decisions);
		List<JsonObject> notices = new ArrayList<>();
		characters.forEach(character -> {
			if (character.get("billing_notice").isJsonObject())
			{
				notices.add(character.getAsJsonObject("billing_notice"));
			}
		});
		assertTrue("the fixtures must show a billing notice", !notices.isEmpty());
		assertDeclares(AccessDecision.BillingNotice.class, notices);
	}

	@Test
	public void requestDtosSerializeExactlyTheStrictBodies() throws Exception
	{
		Gson gson = new Gson();
		assertEquals(fixtureObject("character-detection-request.json"), gson.toJsonTree(
			new CharacterDetectionRequest(7364519283746501928L, "Zezima", CharacterDetectionRequest.MEMBER)));
	}

	@Test
	public void noDtoOfTheAuthenticatedContractReadsALegacyAlias() throws Exception
	{
		// The retired GET contract's members: run_id for identity and a
		// seconds-based generated_at. The authenticated DTOs carry neither.
		for (Class<?> type : new Class<?>[] {RecommendationSet.class, PersonalQuote.class, DecisionAck.class,
			RecommendationRequest.class, DecisionSubmission.class})
		{
			Set<String> names = wireNames(type);
			assertTrue(type.getSimpleName() + " " + names, !names.contains("run_id") && !names.contains("generated_at"));
		}
	}

	/** The type's wire members must equal the union of the fixtures' members, and fit every value. */
	private static void assertDeclares(Class<?> type, List<JsonObject> bodies)
	{
		Set<String> fixtureKeys = new TreeSet<>();
		for (JsonObject body : bodies)
		{
			assertTrue("fixtures of one response share a member set", fixtureKeys.isEmpty()
				|| fixtureKeys.equals(new TreeSet<>(body.keySet())));
			fixtureKeys.addAll(body.keySet());
		}
		assertEquals(type.getSimpleName() + " must declare exactly the served members", fixtureKeys, wireNames(type));

		for (Field field : wireFields(type))
		{
			String name = wireName(field);
			boolean nullable = field.isAnnotationPresent(Nullable.class);
			for (JsonObject body : bodies)
			{
				JsonElement value = body.get(name);
				String where = type.getSimpleName() + "." + name;
				if (value.isJsonNull())
				{
					assertTrue(where + " is null in a fixture, so it must be @Nullable (a primitive would read it as zero)",
						nullable && !field.getType().isPrimitive());
				}
				else
				{
					assertFits(where, field, value);
				}
			}
		}
	}

	private static void assertFits(String where, Field field, JsonElement value)
	{
		Class<?> type = field.getType();
		if (type == List.class)
		{
			assertTrue(where + " is a JSON array", value.isJsonArray());
			return;
		}
		if (type == AccessDecision.class || type == AccessDecision.Allowance.class || type == SellGuidance.class
			|| type == AccessDecision.BillingNotice.class || type.getEnclosingClass() == field.getDeclaringClass())
		{
			assertTrue(where + " is a JSON object", value.isJsonObject());
			return;
		}
		assertTrue(where + " is a JSON primitive", value.isJsonPrimitive());
		JsonPrimitive primitive = value.getAsJsonPrimitive();
		if (type == String.class)
		{
			assertTrue(where + " is a string", primitive.isString());
		}
		else if (type == boolean.class || type == Boolean.class)
		{
			assertTrue(where + " is a boolean", primitive.isBoolean());
		}
		else if (type == int.class || type == Integer.class || type == long.class || type == Long.class)
		{
			assertTrue(where + " is a number", primitive.isNumber());
			assertTrue(where + " is spelled as a whole number", !primitive.getAsString().matches(".*[.eE].*"));
		}
		else if (type == double.class || type == Double.class)
		{
			assertTrue(where + " is a number", primitive.isNumber());
		}
		else
		{
			throw new AssertionError(where + " has an unsupported Java type " + type);
		}
	}

	private static Set<String> wireNames(Class<?> type)
	{
		Set<String> names = new TreeSet<>();
		for (Field field : wireFields(type))
		{
			assertTrue("duplicate wire name " + wireName(field), names.add(wireName(field)));
		}
		return names;
	}

	private static List<Field> wireFields(Class<?> type)
	{
		List<Field> fields = new ArrayList<>();
		for (Field field : type.getDeclaredFields())
		{
			int modifiers = field.getModifiers();
			if (!Modifier.isStatic(modifiers) && !Modifier.isTransient(modifiers) && !field.isSynthetic())
			{
				fields.add(field);
			}
		}
		return fields;
	}

	private static String wireName(Field field)
	{
		SerializedName name = field.getAnnotation(SerializedName.class);
		return name != null ? name.value() : field.getName();
	}

	private static JsonObject fixtureObject(String name) throws IOException
	{
		try (java.io.InputStream in = PluginDtoContractTest.class.getResourceAsStream("/contract/" + name))
		{
			assertNotNull("missing contract fixture " + name, in);
			return new JsonParser().parse(new String(in.readAllBytes(), StandardCharsets.UTF_8)).getAsJsonObject();
		}
	}
}
