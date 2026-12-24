import type { ReactNode } from 'react'
import { Page } from '../../ui/Page'

function Contact() {
  return <a href="mailto:contact@zachjustice.dev">contact@zachjustice.dev</a>
}

function Policy({
  title,
  revision,
  children,
}: {
  title: string
  revision: string
  children: ReactNode
}) {
  return (
    <article className="mx-auto max-w-prose">
      <Page wide title={title} eyebrow="Quality Flipping Algorithm">
        <p className="text-sm text-muted">
          {revision} · Effective on publication
        </p>
        <div className="grid gap-4 [&_h2]:mt-5 [&_h2]:text-2xl [&_p]:m-0">
          {children}
        </div>
      </Page>
    </article>
  )
}

export function Terms() {
  return (
    <Policy revision="Version 1 · December 24, 2026" title="Terms of Service">
      <p>
        These terms cover the Quality Flipping Algorithm (QFA) website and the
        service you connect to through RuneLite. By creating an Account or using
        QFA, you agree to these terms. For help, contact the QFA operator at{' '}
        <Contact />.
      </p>
      <h2>Trading is your decision</h2>
      <p>
        QFA suggests items, prices and quantities for the Old School RuneScape
        Grand Exchange. You place and confirm every offer yourself. Market data
        can be delayed or incomplete. Prices can change before your offer fills,
        and you can lose gold. Check every offer. We cannot guarantee a fill, a
        profit or uninterrupted access.
      </p>
      <h2>Your Account and responsibilities</h2>
      <p>
        Use QFA only if you can legally agree to these terms and are allowed to
        play Old School RuneScape. Obtain any required permission from a parent
        or guardian. Use an email you control, protect your password and linked
        devices, and report suspected unauthorized access promptly. Never give
        QFA your Jagex password.
      </p>
      <p>
        Follow the game rules and applicable law. Do not use QFA to automate
        play, access someone else’s data, submit fabricated trades, bypass usage
        limits or disrupt the service.
      </p>
      <h2 id="billing">Membership and billing</h2>
      <p>
        One Character gets 100 free recommendations per seven-day period. The
        first recommendation or quote request starts the period. Only suggested
        buys you place count. Browsing and skipping are free. Sell guidance for
        those buys continues after you reach the limit.
      </p>
      <p>
        Paid membership replaces the free slot. Unlimited recommendations for
        one Character cost US$1 per month or US$10 per year. Each additional
        US$1 monthly or US$10 yearly adds two Characters, up to seven. Empty
        slots still count toward your price.
      </p>
      <p>
        Stripe charges you at checkout. Paid access starts when payment is
        confirmed and renews automatically at your selected interval until
        canceled. Review the amount due before paying. Adding slots during a
        period can incur a prorated charge. Reductions and interval changes take
        effect at renewal. Failed payments can interrupt paid access.
      </p>
      <p>
        To stop the next charge, sign in and open <a href="/billing">Billing</a>{' '}
        before renewal. Under Renewal, select{' '}
        <strong>Review cancelling renewal</strong>, then{' '}
        <strong>Cancel renewal</strong>. Paid access lasts through the paid
        period. Your primary Character then returns to the free slot and the
        others become inactive. Your Account and history remain.
      </p>
      <p>
        Disconnecting RuneLite leaves billing unchanged. Deleting your Account
        cancels the subscription and ends paid access immediately, without an
        automatic refund or prorated credit. For refund requests or disputed
        charges, email <Contact />. Any mandatory refund and cancellation rights
        apply.
      </p>
      <h2>Your data and third-party materials</h2>
      <p>
        You allow us to use data you provide to run QFA and improve its
        recommendation algorithm. The <a href="/privacy">Privacy Notice</a>{' '}
        explains this use and how to request a full export or deletion.
      </p>
      <p>
        QFA is independent of Jagex, RuneLite and the OSRS Wiki. Old School
        RuneScape and its item artwork belong to Jagex. Market data comes from
        the{' '}
        <a href="https://prices.runescape.wiki/osrs/">
          OSRS Wiki real-time prices API
        </a>
        . The Plugin’s BSD 2-Clause license applies to the Plugin alone.
        Third-party materials remain subject to their own licenses.
      </p>
      <h2>Changes and ending access</h2>
      <p>
        We may change or discontinue features and may suspend or close Accounts
        for abuse, security risks or violations of these terms. You may stop
        using QFA at any time. To close your Account, follow the{' '}
        <a href="/privacy#requests">deletion instructions</a>.
      </p>
      <p>
        We provide QFA as available. To the extent permitted by law, we exclude
        implied warranties and liability for indirect losses arising from use of
        QFA. These terms preserve rights and remedies that the law guarantees
        you.
      </p>
      <p>
        We’ll post revised terms here with a new version date. Review them
        before continuing to use QFA. Contact <Contact /> with any questions.
      </p>
    </Policy>
  )
}

export function Privacy() {
  return (
    <Policy revision="Version 1 · December 24, 2026" title="Privacy Notice">
      <p>
        QFA uses your Grand Exchange activity to suggest trades, show your
        history and improve the recommendation algorithm for all players. You
        can <a href="#requests">request a full export or deletion</a> by email.
      </p>
      <h2>What we collect and why</h2>
      <p>
        <strong>Account and support.</strong> We use your email address, display
        name, password hash, verification status, sessions, linked device
        details and security events to sign you in, restore access and prevent
        abuse. We use messages you send us to answer questions and handle
        requests.
      </p>
      <p>
        <strong>RuneLite.</strong> The configured server sees your IP address
        when the Plugin checks tax rules, even before you connect. This notice
        covers qfaplugin.online. If you enter another server, its operator
        controls the information you send there.
      </p>
      <p>
        Once authorized, the Plugin can automatically detect different
        Characters as you log in. It sends your game account hash, Character
        name, membership, world type, gold balance, Grand Exchange slots,
        offers, transactions, item lookups, preferences and trading decisions.
        We use these to match Characters, track limits, recommend offers and
        calculate results.
      </p>
      <p>
        <strong>Algorithm improvement.</strong> We compare recommendations with
        what you skipped, bought and sold. For example, we can check how often
        offers filled at suggested prices and how long they took, then adjust
        how QFA ranks future suggestions.
      </p>
      <h2>What stays on your device</h2>
      <p>
        The website uses cookies for sign-in and protection against forged
        requests. Browser local storage keeps temporary connection references
        and expiry information so you can finish linking a Plugin. Clearing site
        data can sign you out or interrupt linking.
      </p>
      <p>
        The Plugin remembers chart settings and saves a sign-in credential per
        server, offer snapshots and queued uploads. It can reconnect after a
        restart and upload queued records after you log out of the game. Log out
        of QFA in the Plugin or revoke the device in{' '}
        <a href="/account/devices">Account</a> to stop its access.
      </p>
      <p>
        Account deletion leaves local files and downloaded exports on your
        computer. To remove Plugin records, close RuneLite and delete{' '}
        <code>.runelite/plugin-data/quality-flipping-algorithm</code> in your
        home folder. This removes connections and unsent offers for everyone
        using that folder.
      </p>
      <h2>Who receives information</h2>
      <p>
        <strong>OSRS Wiki.</strong> By default, offer charts request prices
        directly from the Wiki, which sees your IP address and the item even
        when you haven’t connected to QFA. Turn off{' '}
        <strong>Enable page charts</strong> in the Plugin to stop those
        requests.
      </p>
      <p>
        <strong>Stripe.</strong> Stripe processes subscriptions and collects
        payment details directly. We exchange account and billing identifiers,
        plan and payment status with Stripe to manage access, renewals and
        cancellations. See{' '}
        <a href="https://stripe.com/privacy">Stripe’s privacy policy</a>.
      </p>
      <p>
        <strong>Operations.</strong> Hosting, encrypted backup and email
        providers help us store records and deliver messages. Server logs
        include IP addresses, request times and response status for security and
        troubleshooting. When error reporting is enabled, our server relays the
        error type, page route, code locations and release details to Sentry in
        the EU. These reports exclude account details, query strings and error
        messages. We may also disclose information when required by law.
      </p>
      <h2>Retention and deletion</h2>
      <p>
        We keep Account and trading records while your Account is open. Deletion
        removes them from the active database, including your Characters, device
        links and billing records. Anonymous security history remains. We keep
        information needed to complete pending cancellations until Stripe
        confirms. Stripe may retain transaction records under its own
        obligations.
      </p>
      <p>
        Our server is configured to keep rotated access logs for up to 14 days.
        The active log may cover a longer period. Support email and error
        reports are held separately under the providers’ retention settings.
      </p>
      <p>
        Older backups may contain your records. Scheduled backups rotate out,
        while upgrade and maintenance copies can remain until manually removed.
        We keep a deletion receipt with the Account ID and deletion time so we
        can reapply deletions when restoring a backup. Receipts must outlast all
        backups that could contain the Account.
      </p>
      <h2 id="requests">Access, full export, correction or deletion</h2>
      <p>
        Email <Contact /> from your registered address. Tell us whether you want
        access, a full export of your personal data, a correction or deletion of
        your Account and data. We handle requests manually and verify ownership
        before disclosing or deleting records. Never send passwords, email
        sign-in links, cookies or Plugin files.
      </p>
      <p>
        Request your export first if you want a copy. Deletion ends paid access
        immediately and cancels your subscription. To keep your history and stop
        future renewals, see the <a href="/terms#billing">billing terms</a>.
      </p>
      <p>
        Contact us at the same address to object to processing, ask for a
        restriction or raise a privacy concern. Depending on where you live, you
        may also complain to your local data protection authority. We’ll post
        updates to this notice here with a new revision date.
      </p>
    </Policy>
  )
}
