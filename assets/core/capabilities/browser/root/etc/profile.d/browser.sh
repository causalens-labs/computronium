# Point Playwright and agent-browser at the shared Chromium.
export PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright
export AGENT_BROWSER_EXECUTABLE_PATH=/opt/ms-playwright/chrome
export AGENT_BROWSER_IDLE_TIMEOUT_MS=900000
export AGENT_BROWSER_ARGS=--disable-dev-shm-usage
