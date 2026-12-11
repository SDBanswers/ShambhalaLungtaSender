---
title: Your center's details
section: Running your center
level: basics
summary: Set your center's name, address, website and contact e-mail, its sender, who's told about sends and imports, its sending hours, and its campaign settings.
where: /admin/center Config → General
needs: center:manage
covers: config.general
---

[[go /admin/center Config → General]] holds your center's own settings. Opening it needs the permission above, which Center Admins have.

When you're done, choose [[ui globals.buttons.save]]. Saving reloads your center, which takes a few seconds. If a campaign is sending, the reload waits until it has finished, and the page says so: until then, only the sending hours and the footer's details have changed.

## Center

| Setting | What it's for |
|---|---|
| **Name** | Shown in the admin, on your public pages and in e-mails |
| **Postal address**, **Website**, **Contact e-mail** | The details in every campaign's and automation's [footer](/docs/the-footer). Canada's anti-spam law (CASL) requires them, so the page isn't saved without them. The address takes at most 6 lines and needs a street or box number |
| **Language** | Of the admin, your public pages and your automatic e-mails |
| **Logo** | For your public pages and e-mails. Pick one from Media or paste its address |
| **Favicon** | The small icon in browser tabs, a PNG or ICO file |

::: figure center-details-center.webp
The center's name, and the details in every footer.
:::

The **Web address** of your public pages is set when your center is made, and can't be changed here.

::: note
For 30 days after you change the address, website or contact e-mail, a campaign whose text has the old ones written in can still be sent.
:::

If any template lacks the footer, the page names it: campaigns using it can't be sent until it has one.

## E-mail

- **Sender**: the From of your automatic e-mails, and of campaigns that don't set their own, such as `Your Center <news@example.org>`. It must be at one of your center's domains, listed below it: one of the addresses given for that domain, or any address where it says **Any address**.
- **Reply-to**: where replies go. Left empty, they go to the sender. A campaign can set its own.
- **Admin e-mails**: up to 20 addresses, one per line. They're told when a campaign finishes or stops, when an import finishes or fails, when a key or webhook reaches a limit, when your admins reach the day's limit of [opt-in e-mails](/docs/opt-in-emails), and when the center has sent 80% and then all of its [month's e-mails](/docs/your-plan).
- **Daily sending cap**: the most campaign, automation and API e-mails your center sends in any 24 hours; 0 is none. At the cap, campaigns and automations wait. Confirmations and password resets always go. The page shows how many went in the last 24 hours.

Each sending domain shows whether Amazon SES has verified it. Until one is, campaigns can't be sent from it, and your automatic e-mails come from the hub's address under your center's name.

::: ask-superadmins
Your center's sending domains and the addresses it can send from, and its daily sending cap, are set by the hub's superadmins.
:::

## Sending hours

Turn on **Send campaigns and automation e-mails only at set hours**, then choose the hours, at least one day, and your time zone. The hours end the same day they start. Outside them, campaigns and automations wait. Confirmations, password resets, tests and transactional e-mails always go.

See [testing and sending](/docs/testing-and-sending) for how a campaign waits.

## Plan

The **Plan** card shows your center's plan, its monthly limit and how many e-mails have gone this month, and you can choose another plan there. See [your plan and monthly limit](/docs/your-plan).

## Design

**Edit the design** opens your [center design](/docs/the-center-design), the look of your automatic e-mails and public pages.

## Unsubscribing

People who unsubscribe themselves always leave every list and are blocklisted in your center. **Unsubscribing someone from one list here unsubscribes them from all** does the same when an admin, an import or an MCP key unsubscribes someone. It's on, and only the hub's superadmins can turn it off. See [unsubscribes](/docs/unsubscribes).

## Campaigns

- **Make the plain-text version automatically**, for e-mail apps that don't show HTML. A campaign can still have its own.
- **Attachment limit (MB)**: what a campaign's attachments can come to together, up to [[limit attach_max_mb]] MB. At 0, campaigns have no attachments. See [images and files](/docs/images-and-files).
- **Default visual template**: the one new campaigns start from, chosen under [templates](/docs/templates).
- **Add UTM tags to links to**: websites, one per line, whose links get the campaign's name, for your website's analytics. See [writing a campaign](/docs/writing-a-campaign).
