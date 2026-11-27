// Loaded by the page head before the first body paint. Keep this independent
// of the app bundle so the boot card and the first route use the same scale.
(() => {
  const root = document.documentElement;
  const fixed = ["100", "125", "150", "175", "200"];
  let saved;
  try {
    saved = localStorage.getItem("aha2.ui-scale");
  } catch {
    // Browser policy can make local storage unavailable.
  }
  root.dataset.uiScalePreference = fixed.includes(saved) ? saved : "auto";

  const update = () => {
    const preference = root.dataset.uiScalePreference;
    const scale = fixed.includes(preference)
      ? Number(preference) / 100
      : Math.min(3, Math.max(1, Math.min(innerWidth / 1920, innerHeight / 1080)));
    root.style.zoom = String(scale);
    root.style.setProperty("--ui-scale", String(scale));
  };
  update();
  window.addEventListener("resize", update);
})();
