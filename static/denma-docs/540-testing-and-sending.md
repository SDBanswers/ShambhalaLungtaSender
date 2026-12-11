---
title: Testing and sending
section: Campaigns
level: basics
summary: Send yourself a test, then start or schedule a campaign, and pause, cancel or follow it while it sends.
needs: campaigns:manage, campaigns:send
---

Before a campaign goes, look at it, send yourself a test, then start it or set a time.

## Previewing

[[ui campaigns.preview]], above the campaign, shows the e-mail as it's sent, footer and all, with your changes even before they're saved. In the rich text editor, F9 does the same.

::: figure testing-and-sending-preview.webp
The preview: the subject and preview text as the inbox shows them, then the e-mail.
:::

## Sending a test

1. Choose [[ui campaigns.sendTest]], beside [[ui campaigns.start]] or in the preview.
2. Type the addresses to send it to, pressing Enter after each. They must be contacts of your center that you can see.
3. Or choose a **List**, such as your staff list, to send it to that list's subscribed people too. It must be a list you manage, with at most [[limit test_list_max]] people.
4. Choose [[ui campaigns.send]].

::: figure testing-and-sending-test.webp
A test goes to addresses of your center's contacts, or to a small list.
:::

A test needs a subject, but no lists. The campaign stays a draft, and nobody else gets it.

::: note
An address that isn't a contact of your center is left out. If a test doesn't arrive, check that its address is a contact.
:::

## Starting it

On the [[ui globals.terms.campaign]] tab, choose [[ui campaigns.start]]. A box shows what's about to happen: the name, subject, preview text, From and Reply-to, the lists and tags, and how many people it goes to, not counting anyone unsubscribed, blocklisted or unconfirmed on a double opt-in list. Check it, then choose **Start sending now**.

If it has no subject or nobody to go to, the campaign's page opens its [[ui globals.terms.campaign]] tab and says what to add.

## Scheduling it

1. On the [[ui globals.terms.campaign]] tab, turn on [[ui campaigns.sendLater]].
2. Choose the [[ui campaigns.dateAndTime]].
3. Choose [[ui campaigns.schedule]], and confirm.

A scheduled campaign can still be changed. To stop it starting, choose [[ui campaigns.unSchedule]]: it goes back to being a draft.

## What's checked first

A campaign isn't started, scheduled or tested until:

- it has a subject, and someone to go to through its lists, tags or [another list](/docs/choosing-who-gets-it) (a test needs only the subject);
- its From address is one your center may send as;
- its content has no mistakes in its [template tags](/docs/personalising-emails);
- its e-mail has your center's [footer](/docs/the-footer);
- every image it shows from your center's Media is still there;
- its attachments are within your center's limit. See [images and files](/docs/images-and-files).

The message says what's missing.

## While it sends

- [[ui campaigns.pause]], in its menu on [[go /admin/campaigns Campaigns → All campaigns]], stops it for now. [[ui campaigns.send]] in the same menu, or [[ui campaigns.start]] on its page, goes on where it stopped.
- [[ui globals.buttons.cancel]] stops it for good.

The list shows how many have been sent it, and its speed.

Your center may have sending hours, set on [[go /admin/center Config → General]]. A campaign started outside them waits and goes on when they open, and the confirmation says when.

At your center's [monthly limit](/docs/your-plan), the rest of a campaign waits for the next month. The confirmation says so when the plan doesn't leave room for all of it.

::: ask-superadmins
All centers share one sending speed and one daily limit, set by the hub. Near the limit, a campaign sends what it can, and the rest go as the day's room comes back. The confirmation says so.
:::

## E-mails that couldn't be sent

If some e-mails couldn't be sent, the campaign's page says how many and why. Those the mail server asked to try later are tried again by themselves, up to three times. Once the campaign has finished, [[ui "Resend to them"]] sends it again to only those people, when whatever stopped it is fixed.

## Afterwards

The campaign's report is under [[ui globals.terms.analytics]] in its menu (**⋮**): who opened it, who clicked, and who unsubscribed. See [campaign and automation reports](/docs/reports).
