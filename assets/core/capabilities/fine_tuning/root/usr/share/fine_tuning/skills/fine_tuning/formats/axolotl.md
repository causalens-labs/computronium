# Axolotl (`type: chat_template`)

One JSON object per line with a `messages` list in the OpenAI shape, rendered by the model's chat template:

```yaml
datasets:
  - path: dataset.jsonl
    type: chat_template
    field_messages: messages
    roles_to_train: ["assistant"]
```

```json
{"messages":[{"role":"system","content":"You are triage."},{"role":"user","content":"List the files."},{"role":"assistant","content":"","reasoning_content":"The user wants a listing; run ls.","tool_calls":[{"id":"call_1","type":"function","function":{"name":"bash","arguments":{"command":"ls"}}}]},{"role":"tool","tool_call_id":"call_1","name":"bash","content":"a.txt\nb.txt"},{"role":"assistant","content":"There are two files: a.txt and b.txt."}],"tools":[{"type":"function","function":{"name":"bash","description":"","parameters":{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}}}]}
```

Tools: recent Axolotl passes a `tools` field and `tool_calls` to the template (`field_tools` names the column).
Arguments as an object, as for TRL.
Thinking: `reasoning_content` for templates that render it (Qwen3, DeepSeek-R1); otherwise drop it.
Options: `field_tools` defaults to `tools`; `field_thinking` and `template_thinking_key` default to
`reasoning_content`. A template that drops a field needs `message_property_mappings` to keep it.
