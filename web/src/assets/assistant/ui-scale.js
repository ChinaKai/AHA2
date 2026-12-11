// Loaded by the page head before the first body paint. Keep this independent
// of the app bundle so the boot card and the first route use the same scale.
(() => {
  const root = document.documentElement;
  const fixed = ["100", "125", "150", "175", "200"];
  // Settings -> Font size multiplies text sizes only (--font-scale in
  // styles.css). It stacks with the zoom above and defaults to 100%.
  const fonts = ["110", "120", "130", "150", "175", "200"];
  // The server writes both saved values onto <html> (internal/httpapi/web.go
  // localizeIndex), so they are the source of truth; a page served without
  // them (static tests) uses the defaults.
  if (!fixed.includes(root.dataset.uiScalePreference)) root.dataset.uiScalePreference = "auto";
  if (!fonts.includes(root.dataset.fontScalePreference)) root.dataset.fontScalePreference = "100";
  const touchOnly = matchMedia("(pointer: coarse) and (hover: none)");

  const update = () => {
    // Both settings are desktop-only. Mobile is the styles.css 760px
    // breakpoint measured on the window itself, not the zoomed layout, so a
    // large interface scale cannot flip a desktop into mobile and hide its own
    // control. A touch-only phone held sideways is mobile too; a touch-screen
    // laptop still has a hovering fine pointer and stays desktop.
    const mobile = innerWidth <= 760 || (touchOnly.matches && Math.min(innerWidth, innerHeight) <= 760);
    root.toggleAttribute("data-mobile-scale", mobile);
    const preference = root.dataset.uiScalePreference;
    const scale = mobile ? 1 : fixed.includes(preference)
      ? Number(preference) / 100
      : Math.min(3, Math.max(1, Math.min(innerWidth / 1920, innerHeight / 1080)));
    root.style.zoom = String(scale);
    root.style.setProperty("--ui-scale", String(scale));
    root.style.setProperty("--font-scale", String(mobile ? 1 : Number(root.dataset.fontScalePreference) / 100 || 1));
  };
  update();
  window.addEventListener("resize", update);
  touchOnly.addEventListener("change", update);
})();
