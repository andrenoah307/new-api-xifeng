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
