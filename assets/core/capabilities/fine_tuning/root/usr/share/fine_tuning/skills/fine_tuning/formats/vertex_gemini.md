# Vertex AI Gemini supervised tuning

One JSON object per line: `systemInstruction`, `contents` (roles `user` and `model`, each with `parts`) and optional
`tools` with `functionDeclarations`. A call is a `functionCall` part (`args` an object) in a `model` turn; its result
a `functionResponse` part (`response` an **object**: wrap text as `{"output": "..."}`) in the next `user` turn.
Roles must alternate `user` / `model`, starting with `user` and ending with `model`.

```json
{"systemInstruction":{"role":"system","parts":[{"text":"You are triage."}]},"contents":[{"role":"user","parts":[{"text":"List the files."}]},{"role":"model","parts":[{"functionCall":{"name":"bash","args":{"command":"ls"}}}]},{"role":"user","parts":[{"functionResponse":{"name":"bash","response":{"output":"a.txt\nb.txt"}}}]},{"role":"model","parts":[{"text":"There are two files: a.txt and b.txt."}]}],"tools":[{"functionDeclarations":[{"name":"bash","parameters":{"type":"OBJECT","properties":{"command":{"type":"STRING"}},"required":["command"]}}]}]}
```

Thinking: tuning data has no thinking part; drop thinking blocks.
Schema types: Google's tuning examples use uppercase OpenAPI names (`OBJECT`, `STRING`, ...) and one type per
property, never a list: write those. Several calls in one turn are several `functionCall` parts.
