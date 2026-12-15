# OpenAI chat fine-tuning (SFT)

One JSON object per line: `messages` (`system`, `user`, `assistant`, `tool`), optional `tools` (function schemas)
and `parallel_tool_calls`. An assistant tool call is `tool_calls` with `function.arguments` a JSON **string**; the
`tool` message names it by `tool_call_id`. An assistant message may carry `"weight": 0` to skip it in the loss.

```json
{"messages":[{"role":"system","content":"You are triage."},{"role":"user","content":"List the files."},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"ls\"}"}}]},{"role":"tool","tool_call_id":"call_1","content":"a.txt\nb.txt"},{"role":"assistant","content":"There are two files: a.txt and b.txt."}],"tools":[{"type":"function","function":{"name":"bash","parameters":{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}}}]}
```

Thinking: chat SFT has no field for reasoning. Drop thinking blocks, or, only if the user asks, prepend them to the
assistant `content` as plain text (the model then learns to write them out).
Unsure: the exact per-example token limit depends on the base model; check OpenAI's fine-tuning docs for it.
