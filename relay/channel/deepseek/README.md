# DeepSeek native Responses

Use the DeepSeek channel type with a root base URL such as
`https://api.deepseek.com`. Requests use these existing provider routes:

| Client format | Upstream path |
| --- | --- |
| Responses | /responses |
| Chat Completions | /v1/chat/completions |
| Messages | /anthropic/v1/messages |
| FIM Completions | /beta/completions |

Changing the executable alone does not migrate channels configured with another
provider type or an Anthropic base path.

Responses retains the shared JSON/SSE response handling, cached-token accounting
and empty-output zero-charge protection. The existing DeepSeek V4 `-max` and
`-none` model suffixes select Responses reasoning effort and are removed from
the upstream model name. Explicit request reasoning is otherwise preserved.

For the official HTTPS endpoint, tool history is normalized after channel
parameter overrides. Missing or empty plaintext reasoning receives a single-space
protocol placeholder; actual reasoning, tool results and unknown history fields
are preserved. The placeholder is not reconstructed model reasoning. This repair
is skipped when the final reasoning effort is `none`, on other hosts, and for
raw body passthrough.

This selective backport follows upstream commits `9724ef1b2` (native Responses)
and `a3fd673bb` (reasoning replay). It does not introduce relaykit, database
migrations, hosted search/fetch pricing, Responses compaction, or Responses
conversion for channels configured as Claude. Upstream protocol support and
channel migration should be verified separately before deployment.
