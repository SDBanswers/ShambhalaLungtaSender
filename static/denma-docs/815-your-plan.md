---
title: Your plan and monthly limit
section: Running your center
level: basics
summary: See and change your center's plan, how many e-mails it has sent this month, and what happens at its monthly limit.
where: /admin/center Config → General
needs: center:manage
---

Your center's plan sets its monthly limit: how many campaign and automation e-mails it can send in a calendar month. The **Plan** card on [[go /admin/center Config → General]] shows the plan, its price, how many e-mails have gone this month, a change of plan coming and when, and the plans on offer. When your center has a plan, the dashboard shows this month's e-mails too, to all its staff.

## What counts

- Every e-mail of a campaign, an automation or a campaign sent through the [sending API](/docs/the-sending-api) counts, once, when it goes.
- Receipts and other transactional e-mails, password resets, confirmations, opt-in e-mails and tests don't count. They always go.

A center without a plan has no monthly limit, but its e-mails are still counted: the Plan card shows how many.

## At the limit

When the month's e-mails are all sent, campaigns and automations wait until the next month begins, on the date the Plan card shows, then go on where they stopped. A campaign that's sending keeps its place: it isn't cancelled.

If your plan has no e-mails a month, campaigns and automations wait until your center moves to a plan that has some.

Before you start a campaign, the confirmation says if your plan doesn't leave room for all of it in the month it goes, and when the rest go.

The addresses in [Admin e-mails](/docs/center-details) are told when the center has sent 80% of the month's e-mails, and again when it has sent them all.

::: note
As a guide, a contact you e-mail every week takes 4 or 5 e-mails a month: 2,000 contacts e-mailed weekly need up to about 10,000 a month.
:::

## Changing plans

In the Plan card's list of plans, click **Choose** beside the plan you want, and confirm.

- A larger plan applies at once and is billed from this month: campaigns and automations waiting for room go on.
- A smaller one applies from the first day of the next month; the Plan card shows when. Until then, **Stay on it** beside your plan calls the move off.

The hub's superadmins are told of each change.

::: ask-superadmins
For more e-mails than any plan has, or for e-mails this month only, such as to finish a campaign or to test while you move over, ask the hub's superadmins in [[go /admin/support Support]]. E-mails given for the month show on the Plan card, and end with the month.
:::
