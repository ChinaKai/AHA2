// Settings -> Font size: text sizes follow --font-scale (see the token block
// in web/src/styles.css). scripts/build-web.mjs runs every stylesheet through
// scaleFontSizes so each literal px size, including ones added later, follows
// the setting:
//   font-size: 13px        -> font-size: calc(13px * var(--font-scale))
//   font: 600 9px/12px ... -> both the size and the px line-height
//   line-height: 18px      -> scaled too, but only in a rule whose font size
//                             was scaled, so lines do not overlap.
// Only real declarations change: comments, quoted strings and custom
// properties (--anything-font-size) are copied as written.
//
// Terminal output keeps its written size. The hardware terminal's DOM rows
// and the mobile terminal view are fixed character grids (row height, cell
// width and the PTY size are computed from 13px/15px), and a larger font in a
// 15px clipped row cuts accents and line ends off. Rules whose selector names
// one of those surfaces are left alone.
export const FIXED_FONT_SELECTOR = /xterm|mobile-terminal/;

const scaled = value => `calc(${value}px * var(--font-scale))`;
const number = String.raw`(\d*\.?\d+)`;
// (?<![-\w]) keeps custom properties and vendor names such as
// --example-font-size or -x-font out of the match.
const fontSize = new RegExp(String.raw`((?<![-\w])font-size\s*:\s*)${number}px\b`, "g");
const fontShorthand = new RegExp(String.raw`((?<![-\w])font\s*:\s*(?:(?:italic|oblique|normal|bold|bolder|lighter|small-caps|\d00)\s+)*)${number}px(?:\/${number}px\b)?`, "g");
const lineHeight = new RegExp(String.raw`((?<![-\w])line-height\s*:\s*)${number}px\b(?!\s*!important)`, "g");

export function scaleFontSizes(css) {
  // Replace comments and strings with placeholders that contain no CSS
  // syntax, rewrite, then put them back.
  const kept = [];
  const masked = css.replace(/\/\*[\s\S]*?\*\/|"(?:[^"\\\n]|\\[\s\S])*"|'(?:[^'\\\n]|\\[\s\S])*'/g, token => {
    kept.push(token);
    return `\u0000${kept.length - 1}\u0000`;
  });
  const rewritten = masked.replace(/([^{};]*)\{([^{}]*)\}/g, (block, prelude, body) => {
    if (FIXED_FONT_SELECTOR.test(prelude.replace(/\u0000\d+\u0000/g, ""))) return block;
    let sized = false;
    let next = body
      .replace(fontSize, (_, property, value) => {
        sized = true;
        return property + scaled(value);
      })
      .replace(fontShorthand, (_, property, value, height) => {
        sized = true;
        return property + scaled(value) + (height ? "/" + scaled(height) : "");
      });
    if (sized) next = next.replace(lineHeight, (_, property, value) => property + scaled(value));
    return `${prelude}{${next}}`;
  });
  return rewritten.replace(/\u0000(\d+)\u0000/g, (_, index) => kept[Number(index)]);
}
