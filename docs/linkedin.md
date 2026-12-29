# LinkedIn

Personal LinkedIn posts. Off unless `XPOST_LINKEDIN_ENABLED=1`. Nothing is
sent unless `XPOST_LINKEDIN_LIVE=1` and the scheduler is on (or fake).
Approved drafts stay in the queue with no outbound call when live is off.

Accounts are `li:<slug>` (for example `li:alex`). One post, not a thread.
Visibility is `PUBLIC` or `CONNECTIONS`. Cost is `$0.00` (`cost_micros = 0`).
A LinkedIn post does not use the X monthly cap and does not need X rates.

## What a post can carry

Exactly one of:

- text only
- one image (PNG, JPEG or GIF) with alt text
- one PDF carousel (`application/pdf`, a document title of 1 to 200 characters)
- one explicit link preview card (`article` URL, title, description, optional thumbnail)

A link card is never the default. `promotes` does not create one. A PDF
cannot be the thumbnail. See [images.md](images.md) for the upload limits.

## Lint

Shared by Compose, Queue approve, `POST /api/v1/drafts` and `/revise`.

Blocking (`level: "block"`, HTTP 422 on the agent API). Save to queue in
the browser still keeps the draft. Schedule and Approve stay disabled.

| Rule | When |
| --- | --- |
| `too_long` | Raw text or the escaped text is over 3,000 UTF-16 units. A `{{blog_url}}` token reserves the real URL when it is known, otherwise 256 characters, and the send path checks again after substitution. |
| `em_dash` | U+2014 in the body, alt text, document title or article fields. |
| `banned_term` | Case-insensitive whole word or phrase from the account's list, plus `XPOST_BANNED_TERMS`. |
| `structure` | More than one part, a reply, more than one attachment, a link card plus media, a PDF with no title or a title over 200 characters, or a PDF thumbnail. |

Warnings do not block Approve:

| Rule | When |
| --- | --- |
| `hook_length` | The opening line is over 60 characters. |
| `hashtag` | A standalone `#tag`. |
| `link_card` | An explicit link preview card is attached. |
| `spacing` | Another non-rejected LinkedIn post on that account is the same local day, or within 12 hours. Move offers the next clear morning slot. |

Approve also refuses a missing, expired or reconnect connection, and a time
after the token's `expires_at`.

## Zero-click blog promo

Set `promotes` to a blog draft id and put `{{blog_url}}` in the text.
`promo_offset_minutes` defaults to 120 when `proposed_at` is omitted.

The draft does not post until the blog is `posted` and its URL is set
(the publisher has seen HTTP 200). The URL is substituted in the commentary
at send time. An attached image or PDF stays attached. No `content.article`
is added. The stored text keeps the token. If the blog is rejected or more
than 24 hours overdue, the promo returns to pending. Deleting the blog is
409 while a promo points at it.

## Send errors

| Result | What happens |
| --- | --- |
| 401 | The connection is marked reconnect. The draft stays approved. Nothing is retried until you reconnect. |
| 429 | Retry with backoff. |
| Media not ready | Retry with backoff. |
| 409, 5xx, or a timeout after the post call | `unknown`. No automatic retry. Confirm it on LinkedIn, then Mark posted or Retry. |

The log stores `post_id` as `urn:li:share:...` and the feed URL, at `$0.00`.

## Tokens

Access lasts about 60 days and is not refreshed. Settings shows the meter.
From 14 days left, or when a draft is scheduled after `expires_at`, a banner
on Compose, Queue, Schedule and Settings asks you to renew. Expired or a
401 asks you to reconnect. X posts are not affected.

## Schedule

`/schedule` shows LinkedIn drafts next to X posts: pending, approved,
posted and failed items in the week lanes, the day track and the phone
day view. Each LinkedIn item is marked LinkedIn. `kind=linkedin` keeps
only those posts; `kind=x` hides them. `account=li:<slug>` keeps one
LinkedIn lane. Kind and account stay on Prev, Next and the day links.

A LinkedIn promo waiting on its blog uses the same waiting-on-blog marker
as an X promo. Open a LinkedIn item to edit it, or reschedule it from the
calendar the same way as an X post.
