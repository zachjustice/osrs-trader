package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.AccessDecision;
import com.qualityflippingalgorithm.api.CharacterAccess;
import java.time.Instant;
import java.time.ZoneId;
import java.time.format.DateTimeFormatter;
import java.time.format.FormatStyle;
import java.util.List;
import javax.annotation.Nullable;

/**
 * What the Sidebar and the Connection card say about one Character's access
 * and billing, and the remedies they offer for it. Each state has its own
 * message, and upgrading is never the only way out: a cooldown also offers
 * the website's Characters, a pending payment offers nothing to pay twice,
 * and a failed payment or renewal grace asks for the payment to be fixed,
 * since the website sells no second Subscription then.
 *
 * Pure and immutable: the plugin decides where a guide is shown, and each
 * remedy only opens the website (no remedy touches the game or a payment).
 */
public final class AccessGuide
{
	/** A day in the player's own zone and locale. */
	static final DateTimeFormatter DATE = DateTimeFormatter.ofLocalizedDate(FormatStyle.MEDIUM)
		.withZone(ZoneId.systemDefault());
	/** A Usage window's reset, up to a week away, in the player's own zone. */
	static final DateTimeFormatter RESET_TIME = DateTimeFormatter.ofPattern("MMM d, HH:mm")
		.withZone(ZoneId.systemDefault());
	/** A moment in the player's own zone and locale. */
	static final DateTimeFormatter TIME = DateTimeFormatter.ofLocalizedDateTime(FormatStyle.MEDIUM, FormatStyle.SHORT)
		.withZone(ZoneId.systemDefault());

	/** One website destination a guide offers. */
	public enum Remedy
	{
		UPGRADE("Upgrade", "Open billing on the website for this character. You choose and pay there; the plugin never handles payment."),
		FIX_PAYMENT("Fix payment", "Open billing on the website for this character, where you can fix the payment."),
		MANAGE("Manage characters", "Open your Characters on the website to assign or switch this character.");

		public final String label;
		public final String help;

		Remedy(String label, String help)
		{
			this.label = label;
			this.help = help;
		}
	}

	public final String title;
	/** Plain text; the widgets escape it. */
	public final String body;
	/** In the order offered by the Sidebar and Connection card. */
	public final List<Remedy> remedies;

	AccessGuide(String title, String body, List<Remedy> remedies)
	{
		this.title = title;
		this.body = body;
		this.remedies = List.copyOf(remedies);
	}

	/** A detection can report inactivity without a more specific access decision. */
	static AccessGuide inactive()
	{
		return new AccessGuide("Character access inactive",
			"Manage this Character's slot on the website. Select the character name to check its status.", List.of());
	}

	/** What replaces all advice for an inactive Character. */
	public static AccessGuide inactive(CharacterAccess access)
	{
		String notice = access.notice();
		boolean canUpgrade = access.slotCapacity() < 7;
		String title;
		String body;
		List<Remedy> remedies;
		if (CharacterAccess.COOLDOWN.equals(access.reason()))
		{
			title = "Slot in cooldown";
			body = cooldownSentence(access);
			remedies = canUpgrade ? List.of(Remedy.UPGRADE, Remedy.MANAGE) : List.of(Remedy.MANAGE);
		}
		else if (CharacterAccess.NO_CAPACITY.equals(access.reason()))
		{
			title = canUpgrade ? "Upgrade to use this character" : "Manage this character";
			body = slotSentence(access);
			remedies = canUpgrade ? List.of(Remedy.UPGRADE, Remedy.MANAGE) : List.of(Remedy.MANAGE);
		}
		else
		{
			title = "Assign this character";
			body = "A character slot is open. Assign this character to it on the website.";
			remedies = List.of(Remedy.MANAGE);
		}
		if (CharacterAccess.PAYMENT_PENDING.equals(notice))
		{
			if (CharacterAccess.NO_CAPACITY.equals(access.reason())) title = "Character slot unavailable";
			body += " Stripe is confirming an Account payment.";
			remedies = List.of(Remedy.MANAGE);
		}
		else if (CharacterAccess.PAYMENT_FAILED.equals(notice) || CharacterAccess.RENEWAL_GRACE.equals(notice))
		{
			body += CharacterAccess.RENEWAL_GRACE.equals(notice)
				? " Fix your payment" + by(access) + " to keep paid access."
				: " Your last Account payment did not go through. Fix it on the website.";
			remedies = List.of(Remedy.FIX_PAYMENT, Remedy.MANAGE);
		}
		// The website's Primary choice only says which Character keeps free
		// access if paid access ends; operators read it as access itself.
		body += " Making it your Primary character does not assign it.";
		return new AccessGuide(title, body, remedies);
	}

	static final String COUNTED_BUY_HELP = "This buy counts toward your free allowance.";

	/** Counted buys can still be sold after the weekly allowance runs out. */
	static AccessGuide sellOnly()
	{
		return new AccessGuide("Finish your trades",
			"You have no free recommendations left this week. Sell guidance is still available.", List.of());
	}

	/**
	 * The Free allowance is spent and no allocated trade needs a sell: when it
	 * resets, and how to see more now.
	 */
	public static AccessGuide exhausted(@Nullable Long resetAtMs, @Nullable String notice)
	{
		String used = "You used all 100 free recommendations this week. Only buy offers based on a recommendation count.";
		if (resetAtMs != null)
		{
			used += " Resets " + RESET_TIME.format(Instant.ofEpochMilli(resetAtMs)) + ".";
		}
		if (CharacterAccess.PAYMENT_PENDING.equals(notice))
		{
			return new AccessGuide("Payment pending", used + " Stripe is confirming your payment; advice returns once it does.",
				List.of());
		}
		if (CharacterAccess.PAYMENT_FAILED.equals(notice))
		{
			return new AccessGuide("Upgrade to see more", used + " Your last payment did not go through; fix it to upgrade.",
				List.of(Remedy.FIX_PAYMENT));
		}
		return new AccessGuide("Upgrade to see more", used, List.of(Remedy.UPGRADE));
	}

	/**
	 * The billing notice beside advice the Character keeps, or null when
	 * billing needs nothing.
	 */
	@Nullable
	public static AccessGuide notice(CharacterAccess access)
	{
		String notice = access.notice();
		if (CharacterAccess.PAYMENT_PENDING.equals(notice))
		{
			return new AccessGuide("Payment pending", "Payment pending. Your advice continues while Stripe confirms it.",
				List.of());
		}
		if (CharacterAccess.PAYMENT_FAILED.equals(notice))
		{
			return new AccessGuide("Payment failed", "Your last payment did not go through. Fix it on the website.",
				List.of(Remedy.FIX_PAYMENT));
		}
		if (CharacterAccess.RENEWAL_GRACE.equals(notice))
		{
			return new AccessGuide("Renewal payment failed", "Your renewal payment failed. Advice continues"
				+ until(access) + ". Fix your payment to keep paid access.", List.of(Remedy.FIX_PAYMENT));
		}
		return null;
	}

	/** The Connection card shows weekly usage alongside any billing notice. */
	@Nullable
	public static AccessGuide card(CharacterAccess access)
	{
		if (access.inactive())
		{
			return inactive(access);
		}
		if (access.exhausted())
		{
			return exhausted(access.allowanceResetMs(), access.notice());
		}
		AccessGuide billing = notice(access);
		AccessDecision.Allowance allowance = access.allowance();
		if (!CharacterAccess.FREE.equals(access.state()) || allowance == null)
		{
			return billing;
		}
		String usage = allowance.uses() + " out of " + allowance.limit() + " free recommendations used this week.";
		return billing == null ? new AccessGuide("Free recommendations", usage, List.of())
			: new AccessGuide(billing.title, usage + " " + billing.body, billing.remedies);
	}

	private static String reasonSentence(CharacterAccess access)
	{
		if (CharacterAccess.COOLDOWN.equals(access.reason()))
		{
			return cooldownSentence(access);
		}
		if (CharacterAccess.NO_CAPACITY.equals(access.reason()))
		{
			return slotSentence(access);
		}
		return "A character slot is open for this character on the website.";
	}

	private static String slotSentence(CharacterAccess access)
	{
		int capacity = access.slotCapacity();
		String inUse = capacity > 1 ? "All " + capacity + " character slots are in use."
			: capacity == 1 ? "Your one character slot is in use." : "Every character slot is in use.";
		Long deadline = access.reassignmentDeadlineMs();
		return deadline == null ? inUse
			: inUse + " A slot can be reassigned on " + DATE.format(Instant.ofEpochMilli(deadline)) + ".";
	}

	private static String cooldownSentence(CharacterAccess access)
	{
		Long deadline = access.reassignmentDeadlineMs();
		return deadline == null ? "This slot is in its reassignment cooldown."
			: "This slot can be reassigned on " + DATE.format(Instant.ofEpochMilli(deadline)) + ".";
	}

	private static String by(CharacterAccess access)
	{
		Long deadline = access.noticeDeadlineMs();
		return deadline == null ? "" : " by " + TIME.format(Instant.ofEpochMilli(deadline));
	}

	private static String until(CharacterAccess access)
	{
		Long deadline = access.noticeDeadlineMs();
		return deadline == null ? " for now" : " until " + TIME.format(Instant.ofEpochMilli(deadline));
	}
}
