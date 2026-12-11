---
title: What's limited, and why
section: Connecting other systems
level: advanced
summary: The limits your center meets when sending, signing people up and connecting other systems, and where each is explained.
---

Limits keep e-mail wanted and your center's reputation good. Most of them can't be changed. The few you can set are on [[go /admin/center Config → General]] and on each webhook or key.

## Asking people for consent

| What | Limit | More |
|---|---|---|
| Opt-in e-mails to one address, from all centers together | [[limit optin_per_day]] a day | [Opt-in e-mails](/docs/opt-in-emails) |
| Opt-in e-mails your admins ask for with *Send opt-in e-mail* | [[limit admin_optin_per_day]] a day for your center | [Opt-in e-mails](/docs/opt-in-emails) |
| Re-subscription e-mails to one address | one a day, counted in the opt-in limit above | [Unsubscribes](/docs/unsubscribes) |
| How long an opt-in or re-subscription link works | [[limit resubscribe_days]] days | [Opt-in e-mails](/docs/opt-in-emails) |

## Sign-up webhooks

| What | Limit | More |
|---|---|---|
| A Form webhook's sign-ups | [[limit webhook_signups_hour]] an hour to start with, up to [[limit webhook_signups_max]] | [Website sign-up webhooks](/docs/website-sign-up-webhooks) |
| Consent e-mails from your Form webhooks | [[limit form_consent_per_day]] a day | [Website sign-up webhooks](/docs/website-sign-up-webhooks) |
| Consent e-mails from your Server webhooks, shared ones too | [[limit server_consent_per_day]] a day | [Website sign-up webhooks](/docs/website-sign-up-webhooks) |
| People Server webhooks subscribe again at once | [[limit webhook_resub_per_day]] a day | [Website sign-up webhooks](/docs/website-sign-up-webhooks) |
| New tags a Server webhook may add | [[limit tags_created_per_day]] a day | [Website sign-up webhooks](/docs/website-sign-up-webhooks) |
| Webhooks your center can have | [[limit webhooks_max]] | [Website sign-up webhooks](/docs/website-sign-up-webhooks) |

## The sending API and AI assistants

| What | Limit | More |
|---|---|---|
| E-mails one sending key sends | its own daily limit, [[limit api_daily_default]] a day to start with | [The sending API](/docs/the-sending-api) |
| Sending keys your center can have | [[limit api_keys_max]] | [The sending API](/docs/the-sending-api) |
| Requests one sending key makes | [[limit api_per_minute]] a minute | [The sending API](/docs/the-sending-api) |
| A deleted sending key can be restored for | [[limit api_key_restore_days]] days | [The sending API](/docs/the-sending-api) |
| MCP keys your center can have | [[limit mcp_keys_max]] | [AI assistants and MCP keys](/docs/ai-assistants-and-mcp-keys) |
| Requests one MCP key makes | [[limit mcp_per_minute]] a minute | [AI assistants and MCP keys](/docs/ai-assistants-and-mcp-keys) |

## Contacts, tags and campaigns

| What | Limit | More |
|---|---|---|
| Campaign and automation e-mails in a calendar month | your plan's monthly limit (none without a plan) | [Your plan and monthly limit](/docs/your-plan) |
| Other names for one tag | [[limit tag_other_names]] | [Other names for a tag](/docs/other-names-for-tags) |
| A campaign's attachments together | [[limit attach_default_mb]] MB to start with, up to [[limit attach_max_mb]] MB | [Images and files](/docs/images-and-files) |
| Any upload or request | [[limit request_max_mb]] MB | [Images and files](/docs/images-and-files) |
| Saves kept in an item's edit history | [[limit edit_versions_max]] | [Edit history](/docs/edit-history) |
| A sent campaign's edit history is kept | [[limit edit_versions_sent_days]] days after it ends | [Edit history](/docs/edit-history) |

A template's or automation's edit history is kept for a year, and a campaign's until it ends.

::: note
When a limit is reached, the page or the answer says so.
:::

::: ask-superadmins
How fast e-mail is sent, how much all centers send in a day, and the limits of a webhook shared by many centers belong to the hub.
:::
