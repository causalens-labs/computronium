# Hugging Face TRL SFTTrainer / Unsloth (conversational)

One JSON object per line: `messages` and, for tool use, a `tools` column of JSON schemas
(`{"type":"function","function":{...}}`). The model's chat template renders both, so what survives depends on the
template. `tool_calls[].function.arguments` is an **object** here (most HF templates expect a dict, not a string).
The `tool` message carries `name` and `tool_call_id`: templates read one or the other.

```json
{"messages":[{"role":"system","content":"You are triage."},{"role":"user","content":"List the files."},{"role":"assistant","content":"","reasoning_content":"The user wants a listing; run ls.","tool_calls":[{"id":"call_1","type":"function","function":{"name":"bash","arguments":{"command":"ls"}}}]},{"role":"tool","tool_call_id":"call_1","name":"bash","content":"a.txt\nb.txt"},{"role":"assistant","content":"There are two files: a.txt and b.txt."}],"tools":[{"type":"function","function":{"name":"bash","description":"","parameters":{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}}}]}
```

Thinking: `reasoning_content` on the assistant message, which templates such as Qwen3 and DeepSeek-R1 render inside
`<think>`; gpt-oss templates read `thinking` instead. A template without either ignores it: check the target model's
`chat_template` and rename the field, or drop thinking.
Train on assistant turns only with `SFTConfig(assistant_only_loss=True)` (needs a template with generation markers).
Unsloth loads the same file with `load_dataset("json", ...)` and its `get_chat_template`.
