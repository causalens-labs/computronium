---
name: patchright
description: Browse the web with headed Google Chrome driven by Patchright, the Playwright fork without automation leaks, through patchright-cli. Load when a task needs a real browser on sites that block bots.
---

# patchright

`patchright-cli` runs the VM's one Google Chrome, headed on the display service's X server (`DISPLAY=:99`), never
headless, as headless is detected on most protected sites. Any command starts Chrome when it is not running; a daemon
keeps it open between commands.

```
patchright-cli open https://example.com    # prints: title | url
patchright-cli snapshot                    # the page as an accessibility tree: - link "Learn more" [ref=e13]
patchright-cli click e13
patchright-cli fill e3 'search terms'      # replaces an input's value
patchright-cli press Enter
patchright-cli screenshot                  # prints the PNG path; read it to see the page
patchright-cli stop                        # closes Chrome
```

- Refs come from the latest `snapshot`. Take a new one after anything changes the page, then act on its refs.
- Prefer `snapshot` to screenshots for reading; use a screenshot when layout or images matter.
- Big pages: `snapshot -d 3` outlines the page (landmarks, sections and their refs), then `snapshot REF -d N` expands
  one part. Or `snapshot > /tmp/s.txt` and grep it.
- Downloads, PDFs too, land in `~/Downloads`: the command that started one prints `downloaded PATH`, `downloads`
  lists them.
- Other commands: `type`, `select`, `hover`, `scroll [up]`, `back`, `forward`, `reload`, `eval`, `tabs`, `tab N`,
  `newtab [URL]`, `closetab`, `window`, `start`, `restart`. `patchright-cli COMMAND -h` explains each.
- It is the VM's only Chrome, with one window: `google-chrome` and the display's menu show it. A person watching the
  display sees your active tab, and a tab they select or browse in becomes your active tab; `window [URL]` shows it.
- Tabs a click opens become active. `tabs` marks the active one with `*`.
- Chrome hung, or you need a fresh identity: `patchright-cli restart`, or `restart --profile DIR` for another profile.
  The default `~/.chrome-profile` keeps its cookies, session ones too, across VMs through Computronium's `browser` cache.
  Its saved passwords, caches, localStorage and IndexedDB last only as long as this VM.
- Chrome stays open across commands and runs for as long as the VM lives, with its tabs and logins. Every command
  starts it when it is not running, also after it crashed or was closed.
- At most 4 tabs: past that, each command closes the oldest ones other than the active tab.
- A CAPTCHA or login you cannot pass: stop and say so, with a screenshot.
- Log: `/tmp/patchright-cli-<uid>.log`.

## Scripts

For loops, scraping many pages, or anything the CLI lacks (file uploads, JS dialogs, waiting for an element, mouse
clicks at coordinates or drags, cookies), attach a Patchright script to the same Chrome. Never launch another Chrome: there is
only ever one, `patchright-cli`'s.

```python
import subprocess
from patchright.sync_api import sync_playwright

subprocess.run(["patchright-cli", "start"], check=True)    # prints the CDP URL; a no-op when Chrome runs
with sync_playwright() as p:
    browser = p.chromium.connect_over_cdp("http://127.0.0.1:9222")
    ctx = browser.contexts[0]
    page = ctx.new_page()
    page.goto("https://example.com")
    print(page.aria_snapshot(mode="ai"))
    page.locator("aria-ref=e13").click()
    page.close()
    browser.close()                                         # disconnects; Chrome stays
```

- Attach with Patchright only. Another CDP client (Puppeteer, plain Playwright) brings back the leaks Patchright removes.
- Do not set `user_agent`, `extra_http_headers` or add stealth plugins: they make the fingerprint inconsistent.
- `page.on("console")` gets nothing: Patchright disables the console API to stay undetected.
