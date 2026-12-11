// Loaded by the page head before the first body paint. Keep this independent
// of the app bundle so the boot card and the first route use the same scale.
(() => {
  const root = document.documentElement;
  const fixed = ["100", "125", "150", "175", "200"];
  // Settings -> Font size multiplies text sizes only (--font-scale in
  // styles.css). It stacks with the zoom above and defaults to 100%.
  const fonts = ["110", "120", "130"];
  let saved, font;
  try {
    saved = localStorage.getItem("aha2.ui-scale");
    font = localStorage.getItem("aha2.font-scale");
  } catch {
    // Browser policy can make local storage unavailable.
  }
  root.dataset.uiScalePreference = fixed.includes(saved) ? saved : "auto";
  root.dataset.fontScalePreference = fonts.includes(font) ? font : "100";

  const update = () => {
    const preference = root.dataset.uiScalePreference;
    const scale = fixed.includes(preference)
      ? Number(preference) / 100
      : Math.min(3, Math.max(1, Math.min(innerWidth / 1920, innerHeight / 1080)));
    root.style.zoom = String(scale);
    root.style.setProperty("--ui-scale", String(scale));
    root.style.setProperty("--font-scale", String(Number(root.dataset.fontScalePreference) / 100 || 1));
  };
  update();
  window.addEventListener("resize", update);
})();
