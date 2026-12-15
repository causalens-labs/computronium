# Together AI fine-tuning (conversational)

One JSON object per line: `messages` with `system`, `user`, `assistant` (and `tool`) roles, the OpenAI shape.
Together trains on assistant messages by default (`--train-on-inputs auto`).

```json
{"messages":[{"role":"system","content":"You are triage."},{"role":"user","content":"List the files."},{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"ls\"}"}}]},{"role":"tool","tool_call_id":"call_1","content":"a.txt\nb.txt"},{"role":"assistant","content":"There are two files: a.txt and b.txt."}],"tools":[{"type":"function","function":{"name":"bash","parameters":{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}}}]}
```

Check the file with `together files check dataset.jsonl` before uploading.
Tools: Together supports `tools` and `tool_calls`, `arguments` a JSON string, as above.
Thinking: a `reasoning` field on assistant messages, for reasoning models. Together documents tool calling and
reasoning as separate formats, not both in one line: with tools, drop thinking unless the chosen model's docs allow it.
