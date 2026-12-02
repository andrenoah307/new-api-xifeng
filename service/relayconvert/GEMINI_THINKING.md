# Gemini thinking parameters and usage logs

Reviewed on 2026-12-02 against upstream `04dfcbb7128982d78b63a2ecb15f6d20c7305f44`.
This note describes current behavior and known gaps; it does not change request
adaptation, model defaults, or billing.

## Provider semantics

- `thinkingLevel` selects a model-specific reasoning tier. It is not a token
  count or a measurement of the reasoning actually performed.
- `thinkingBudget` is a separate token budget. Zero, dynamic `-1`, and positive
  values have distinct meanings; supported ranges depend on the model.
- Google's GenerateContent guidance uses budgets for Gemini 2.5 and levels for
  newer models. It warns that Gemini 4 rejects budgets and that specifying both
  a level and a budget is invalid. Third-party compatibility endpoints may differ.
- Neon/Hydrogen support low, medium, high, and xhigh, with high as the documented
  default. Carbon/Argon support low, medium, and high, defaulting to medium.
- Omission does not mean disabled thinking. A provider default is not an explicit
  client setting and must not be presented as an observed request parameter.
- `includeThoughts` controls returned thought content; `thoughtsTokenCount`
  measures usage. Neither provides a reliable inverse mapping to a level.

Sources (consult the model and API version before applying a rule):

- [Google thinking guide](https://ai.google.dev/gemini-api/docs/thinking)
- [Google Cloud GenerateContent thinking guide](https://docs.cloud.google.com/gemini-enterprise-agent-platform/models/thinking)
- [Google ThinkingConfig reference](https://googleapis.github.io/js-genai/release_docs/interfaces/types.ThinkingConfig.html)

The first guide currently emphasizes Interactions. Its top-level
`generation_config.thinking_level` examples are not the GenerateContent JSON
contract `generationConfig.thinkingConfig.thinkingLevel`.

## Current logging contract

`relay/common/reasoning_effort.go` extracts explicit Gemini levels into
`ReasoningEffort` and preserves budgets separately in `ThinkingBudget`.
`service/log_info_generate.go` writes them as `reasoning_effort` and
`thinking_budget`. Known level spelling is normalized only for logging; unknown
values are retained without claiming the provider supports them.

Native requests are sampled before passthrough/conversion in
`relay/gemini_handler.go`. OpenAI `extra_body.google.thinking_config` is sampled
after conversion in `internal/oai_chat/to_gemini_chat_req.go`. A budget of 4096
therefore does not synthesize a `medium` log entry. This distinction is deliberate.

Existing tests in `service/gemini_reasoning_log_test.go` cover explicit levels,
nested snake_case aliases, missing values, budgets 0/-1/positive, and OpenAI extra
body conversion. These tests validate metadata, not provider acceptance.

## Comparison with upstream

Upstream `relay/common/relay_info.go:reasoningEffortFromRequest` also derives an
effort from a budget when no level is provided. Its
`relaykit/relayconvert/reasoning/intent.go:EffortFromBudget` maps 0 to none,
negative values to high, 1..1024 to low, 1025..8192 to medium, and larger budgets
to high. These thresholds are gateway policy, not a Google-defined equivalence.

Upstream `relaykit/relayconvert/reasoning/gemini.go` goes further: it distinguishes
budget/level model capabilities, resolves conflicting fields, converts budgets
for level-based models, and returns diagnostics for adjustments. Copying only
its inferred log value would omit the corresponding adaptation and provenance.

## Known limitations and follow-up design

1. Current `internal/shared/gemini/request.go:ApplyThinkingConfig` can generate
   budgets for `-thinking` and `-thinking-N` model aliases without a Gemini 4
   capability guard. Explicit native/extra-body budgets and conflicting fields
   can also pass through. Logging those values is not evidence of valid official
   Gemini 4 requests.
2. Plain OpenAI `reasoning_effort` with an unsuffixed Gemini model is not directly
   mapped to `thinkingLevel` by the current converter. The request-side effort
   can appear in metadata without proving it was applied upstream.
3. Native metadata is captured before later parameter overrides. Passthrough,
   model suffixes, conversions, and overrides must all be considered before
   calling a logged field the final effective upstream configuration.
4. Top-level GenerateContent `generation_config` is not currently a DTO alias;
   nested snake_case support must not be generalized to the whole request.

For a future adaptation change, retain explicit request metadata, capture the
final emitted configuration separately with its source, and label any inferred
mapping as policy. Decide validation versus conversion per model/API, preserve
passthrough semantics, and test suffix/extra-body/override precedence. Do not
silently turn a budget into a displayed official level or add provider defaults
to historical logs. Such changes affect latency and cost and require their own
behavioral validation; this analysis does not implement them.

## Model discovery metadata (2026-12-02)

`GET /v1beta/models` and `GET /v1beta/models/{model}` expose the same authorized
model set as the existing model list, including its token, billing, group, and
region filters. Discovery does not enable additional model IDs or effort aliases.
Resource names use Google's `models/{id}` form; `baseModelId` remains the public
gateway ID even when a channel maps it to another upstream model.

For each visible model, discovery selects an enabled Gemini channel from the
caller's eligible groups, honoring channel priority, user-group exclusions, and
cooling. It fetches that channel's model list using an enabled channel key and
its configured proxy. Only recognized Model fields are forwarded; keys, channel
configuration, upstream errors, and unlisted models are not returned. Vertex and
non-Gemini channel types currently use the local fallback, not guessed discovery
authentication. Metadata is representative of the selected channel, not a
guarantee that every routing candidate has identical capabilities.

Upstream fields take precedence. Missing/null fields use the reviewed fallback;
explicit `thinking:false` and numeric zero are preserved. A false thinking value
also suppresses fallback effort levels. A malformed response or failed request
does not fail the public model list. Unknown models receive no invented limits
or thinking support.

| Exact model ID | Thinking levels | Input/context ceiling | Synchronous output ceiling |
| --- | --- | ---: | ---: |
| gemini-4-carbon | low, medium, high | 1048576 | 65536 |
| gemini-4-argon | low, medium, high | 1048576 | 65536 |
| gemini-4-neon | low, medium, high, xhigh | 1048576 | 65536 |
| gemini-4-hydrogen | low, medium, high, xhigh | 1048576 | 65536 |

These exact-ID fallbacks set `thinking:true` and advertise `generateContent` and
`countTokens`. The context ceiling is shared by input and output; it is not a
promise that both maxima can be used simultaneously. Extended long-decode
limits and model defaults are not advertised as synchronous guarantees.

The public `thinking` boolean and token/method fields follow Google's
[Model resource](https://ai.google.dev/api/models). `supportedThinkingLevels` is
an additive gateway extension, not a documented Google Model field or a claim
that any specific client consumes it. Review fallback values against the model
pages for [Carbon](https://ai.google.dev/gemini-api/docs/models/gemini-4-carbon),
[Argon](https://ai.google.dev/gemini-api/docs/models/gemini-4-argon),
[Neon](https://ai.google.dev/gemini-api/docs/models/gemini-4-neon), and
[Hydrogen](https://ai.google.dev/gemini-api/docs/models/gemini-4-hydrogen).

The per-process LRU holds at most 32 channel metadata entries, with a five-minute
success TTL and a 30-second failure TTL. Its key includes channel ID and a hash
of endpoint, credential, and proxy; key changes cannot reuse the old cache.
Concurrent misses are coalesced. Each fetch has a two-second deadline, at most
five pages, and a total two-MiB body limit; a public request has a four-second
metadata deadline and at most eight channel lookups. Redirects are refused so
channel credentials cannot follow them. Discovery never advances polling keys,
updates channel health, or sends a generation request.

[Antigravity /effort](https://antigravity.google/docs/cli/commands/effort) documents
model-dependent variants and distinct interactive/headless behavior. Its
[enterprise guide](https://antigravity.google/docs/enterprise) specifies CLI
v1.2.11 or later for mid-session effort switching. Correct discovery metadata
removes a gateway omission, but `/effort` must still be verified with the actual
client version and provider mode; no undocumented client capability switch is
assumed. This change does not alter the request-adaptation limitations above.
