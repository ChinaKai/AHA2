// Playwright tab helpers kept separate from host.mjs so their failure cleanup
// can be unit-tested without launching a real browser.

export const NAVIGATION_TIMEOUT_MS = 30_000;
export const START_PAGE_URL = "https://aha2.invalid/browser-newtab";

const startPageHTML = `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>新标签页 · AHA</title>
<style>
  body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: #f3f6f4; color: #20242a; font: 16px system-ui, sans-serif; }
  main { width: min(480px, 80vw); padding: 32px; background: #fff; border: 1px solid #dfe5e1; border-radius: 14px; }
  h1 { margin-top: 0; font-size: 22px; }
  form { display: flex; gap: 8px; }
  input, button { padding: 10px 12px; border: 1px solid #cfd8d2; border-radius: 8px; font: inherit; }
  input { flex: 1; min-width: 0; }
  button { background: #23584d; color: #fff; cursor: pointer; }
</style>
<main>
  <h1>AHA 内置浏览器</h1>
  <p>在共享面板的地址栏输入网址，或在这里搜索网页。</p>
  <form action="https://www.bing.com/search" method="get" role="search">
    <input type="search" name="q" placeholder="搜索网页" aria-label="搜索网页" required>
    <button type="submit">搜索</button>
  </form>
</main>
</html>`;

async function registerStartPage(page) {
  // Serve this document inside the browser, independent of the Owner Web
  // origin, DNS or any service listening on the host's loopback interface.
  await page.route(START_PAGE_URL, route => {
    if (!route.request().isNavigationRequest() || route.request().method() !== "GET") {
      return route.abort();
    }
    return route.fulfill({
      contentType: "text/html; charset=utf-8",
      headers: {
        "Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; form-action https://www.bing.com; base-uri 'none'; frame-ancestors 'none'",
        "Referrer-Policy": "no-referrer",
      },
      body: startPageHTML,
    });
  });
}

export async function openTabPage(context, targetURL, id, timeout = NAVIGATION_TIMEOUT_MS) {
  const page = await context.newPage();
  try {
    if (targetURL === START_PAGE_URL) await registerStartPage(page);
    await page.goto(targetURL, {waitUntil: "domcontentloaded", timeout});
    return {
      id,
      page,
      url: page.url(),
      title: await page.title(),
    };
  } catch (error) {
    // A failed navigation must not leave an orphan page the Owner can see but
    // AHA has no tab record for. Close it before reporting the failure.
    await page.close().catch(() => {});
    throw error;
  }
}

export async function navigatePage(page, targetURL, timeout = NAVIGATION_TIMEOUT_MS) {
  await page.goto(targetURL, {waitUntil: "domcontentloaded", timeout});
  return {
    url: page.url(),
    title: await page.title(),
  };
}
