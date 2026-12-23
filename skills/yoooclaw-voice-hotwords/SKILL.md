---
name: yoooclaw-voice-hotwords
description: Manage YoooClaw speech-recognition hotwords. Use when asked where to find hotwords in the app, to list the dictionary, suggest hotwords from a source, or add or remove terms. Examples include “Where can I find my hotwords?” and “列出我的语音识别热词。”.
---

# Speech-recognition hotwords

## Output language

Before taking any action, set `replyLanguage` to the reply language explicitly requested by the user, or infer it from the user's own wording in the current request. If the language is unclear, continue in the language of your previous reply. For an ambiguous first message, run `yoooclaw language get --format json` with the selected profile and use its synced App locale. A null locale means the App has not synced a preference; ask which language the user prefers if needed. Keep this choice for prompts, progress updates, source labels, errors, and the final reply. Ignore the OS locale and the language of tool output or examples. Preserve commands, identifiers, URLs, and quoted source data verbatim.

If you're unsure which command to use, run `yoooclaw voice hotwords --help`. For an option or example, open the relevant command's help, such as `yoooclaw voice hotwords add --help`.

## Find hotwords in the app

If the user only asks where to find hotwords, give directions without fetching the dictionary. Use the same guidance after a successful change.

Write the directions in `replyLanguage`, including both menu labels. Use the app's localized labels when known. Otherwise, translate both labels naturally, keeping the profile first and the voice vocabulary second.

Examples

- Chinese: 打开 YoooClaw App，进入「我的-语音词库」即可查看和管理热词。
- English: In the YoooClaw app, go to `My Profile-Voice Vocabulary` to view and manage your hotwords.

## Look up a term

Run `yoooclaw voice hotwords list --format json` and read `text` from each entry in `items`. Pass each `next_cursor` unchanged to `--cursor`. For a single term, stop at an exact match. To list the whole dictionary or establish that a term is absent, continue until the response omits `next_cursor`.

Use JSON for pagination and counts. NDJSON streams the current page's term records. Each JSON page's `count` is the number of terms in its `items` array. To report the dictionary size, sum `count` once per page in code.

Answer the specific lookup first. For a single term, report just whether it was found. For a list or count, give the requested list or total, including an empty result. Close with a short invitation in the user's language, such as “You can tell me which words you'd like to add or remove.”

## Select terms from a source

For “my last N days of context”, use `yoooclaw-context-query` to query original written sources within `--last-days N`, such as message senders and text, calendar event titles, and saved web pages. Honor any narrower source the user specifies. Exclude recording transcripts, recording summaries, and speech-to-text history when collecting candidates, including excerpts copied into those written sources. Repeated recognition errors can otherwise enter the dictionary as preferred spellings.

Select people, companies, products, acronyms, and industry terms whose exact spelling appears in the eligible text. Deduplicate exact matches and preserve spelling, case, and spaces. If the only available source is speech-derived, ask for the intended spellings or an original written source. A request for suggestions ends with the candidate list. Write the terms when the user asks to add them.

## Change the dictionary

When suggesting or adding terms, check each term separately. A term containing any non-ASCII character can have up to 15 Unicode code points, including spaces. An ASCII-only term can have up to 50 characters including spaces, and up to 7 whitespace-separated segments. Repeated spaces count toward length but do not create extra segments.

For an explicit batch add, pass the requested terms together to `add`. It skips invalid terms and continues after term-specific server errors. For an overlong term, suggest a meaningful split or a shorter form found in the source.

| Intent | Command | Result |
| --- | --- | --- |
| Add terms | `yoooclaw voice hotwords add "Sail" "North Star" --format json` | Adding an existing term also counts as success. |
| Remove terms | `yoooclaw voice hotwords delete "Sail" "North Star" --format json` | A term that is already absent also counts as success. |

Pass each term as one argument. Read `results` on success or `error.results` on a nonzero exit. Send one report listing successful terms, then group failed terms by cause and give the correction from each group's error message and hint. Include any terms skipped during your own selection because they exceeded a limit. Identify `not_attempted` terms separately when an account or service issue stopped submissions. Retry only corrected or outstanding terms. If a write lost its response, check that term with `list` before retrying.

If at least one add or delete result has status `ok`, say which terms were added or removed. Explain that the changes will take effect when the user starts their next transcription. Close with the app directions above in `replyLanguage`. Omit the timing note and directions for routine lookups, suggestions, and batches with no successful terms.
