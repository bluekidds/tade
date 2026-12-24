// Draws `tmux capture-pane -e` frames as a terminal window (one cell at a time, so borders always line up).
// node render.js <frames dir> <png dir> <cols> <rows> <sidebar.png>
const fs = require('fs'), path = require('path');
const { chromium } = require('playwright');
const [dir, out, COLS, ROWS, still] = process.argv.slice(2);

const BASE = ['#1c1c1c', '#d75f5f', '#5faf5f', '#d7af5f', '#5f87d7', '#af87d7', '#5fafaf', '#d0d0d0',
  '#767676', '#ff8787', '#87d787', '#ffd787', '#87afff', '#d7afff', '#87d7d7', '#ffffff'];
function c256(n) {
  if (n < 16) return BASE[n];
  if (n >= 232) { const v = 8 + (n - 232) * 10; return `rgb(${v},${v},${v})`; }
  const v = [0, 95, 135, 175, 215, 255]; n -= 16;
  return `rgb(${v[Math.floor(n / 36)]},${v[Math.floor(n / 6) % 6]},${v[n % 6]})`;
}
const wide = cp => (cp >= 0x1100 && cp <= 0x115f) || (cp >= 0x2e80 && cp <= 0xa4cf) || (cp >= 0xac00 && cp <= 0xd7a3) ||
  (cp >= 0xf900 && cp <= 0xfaff) || (cp >= 0xff00 && cp <= 0xff60) || cp >= 0x1f300;

function parse(text) {
  let st = {};
  return text.split('\n').slice(0, +ROWS).map(line => {
    const cells = [];
    const re = /\x1b\[([0-9;:]*)m|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|[\x0e\x0f]|([^])/gu;
    let m;
    while ((m = re.exec(line))) {
      if (m[1] !== undefined) {
        const p = m[1].split(/[;:]/).map(Number);
        for (let i = 0; i < p.length; i++) {
          const n = p[i];
          if (n === 0) st = {};
          else if (n === 1) st.b = 1; else if (n === 2) st.d = 1; else if (n === 7) st.r = 1;
          else if (n === 22) { st.b = 0; st.d = 0; } else if (n === 27) st.r = 0;
          else if (n >= 30 && n <= 37) st.fg = c256(n - 30); else if (n >= 90 && n <= 97) st.fg = c256(n - 82);
          else if (n >= 40 && n <= 47) st.bg = c256(n - 40); else if (n >= 100 && n <= 107) st.bg = c256(n - 92);
          else if (n === 39) st.fg = 0; else if (n === 49) st.bg = 0;
          else if (n === 38 || n === 48) {
            const key = n === 38 ? 'fg' : 'bg';
            if (p[i + 1] === 5) { st[key] = c256(p[i + 2]); i += 2; }
            else if (p[i + 1] === 2) { st[key] = `rgb(${p[i + 2]},${p[i + 3]},${p[i + 4]})`; i += 4; }
          }
        }
      } else if (m[3] !== undefined) {
        const w = wide(m[3].codePointAt(0)) ? 2 : 1;
        cells.push({ ch: m[3], w, ...st });
      }
    }
    return cells;
  });
}

const draw = ({ rows, cols, nrows }) => {
  const cw = 9, ch = 19, pad = 10, bar = 26;
  const cv = document.getElementById('c'), s = window.devicePixelRatio;
  const W = cols * cw + pad * 2, H = nrows * ch + pad * 2 + bar;
  cv.width = W * s; cv.height = H * s; cv.style.width = W + 'px'; cv.style.height = H + 'px';
  const g = cv.getContext('2d'); g.scale(s, s);
  g.fillStyle = '#121212'; g.fillRect(0, 0, W, H);
  ['#ff5f57', '#febc2e', '#28c840'].forEach((c, i) => { g.fillStyle = c; g.beginPath(); g.arc(16 + i * 18, 13, 5.5, 0, 7); g.fill(); });
  // which sides of the cell a box-drawing character reaches: left, right, up, down
  const BOX = { '─': 'lr', '│': 'ud', '┌': 'rd', '┐': 'ld', '└': 'ru', '┘': 'lu', '├': 'udr', '┤': 'udl', '┬': 'lrd', '┴': 'lru', '┼': 'lrud', '╭': 'rd', '╮': 'ld', '╰': 'ru', '╯': 'lu', '━': 'lr', '┃': 'ud' };
  rows.forEach((row, y) => {
    let x = 0;
    for (const c of row) {
      if (x >= cols) break;
      let fg = c.fg || '#d0d0d0', bg = c.bg || '#121212';
      if (c.r) [fg, bg] = [bg, fg];
      const px = pad + x * cw, py = bar + pad + y * ch;
      g.fillStyle = bg; g.fillRect(px, py, cw * c.w, ch);
      g.globalAlpha = c.d ? 0.6 : 1;
      const box = BOX[c.ch];
      if (box) {
        g.strokeStyle = fg; g.lineWidth = 1; g.beginPath();
        const mx = px + 4.5, my = py + 9.5;
        for (const side of box) {
          g.moveTo(mx, my);
          if (side === 'l') g.lineTo(px, my); if (side === 'r') g.lineTo(px + cw, my);
          if (side === 'u') g.lineTo(mx, py); if (side === 'd') g.lineTo(mx, py + ch);
        }
        g.stroke();
      } else if (c.ch !== ' ') {
        g.fillStyle = fg; g.textBaseline = 'alphabetic';
        g.font = `${c.b ? 'bold ' : ''}14px "JetBrains Mono", "DejaVu Sans Mono", "Noto Color Emoji", monospace`;
        g.fillText(c.ch, px, py + 14, cw * c.w);
      }
      g.globalAlpha = 1;
      x += c.w;
    }
  });
};

(async () => {
  fs.mkdirSync(out, { recursive: true });
  const frames = fs.readdirSync(dir).filter(f => f.endsWith('.ans')).sort()
    .map(f => ({ t: parseInt(f, 10), text: fs.readFileSync(path.join(dir, f), 'utf8') })).filter(f => f.text.trim());
  const uniq = frames.filter((f, i) => i === 0 || f.text !== frames[i - 1].text);
  const end = frames[frames.length - 1].t + 1500;
  const browser = await chromium.launch();
  const open = async scale => {
    const page = await browser.newPage({ deviceScaleFactor: scale });
    await page.setContent('<body style="margin:0"><canvas id="c"></canvas>');
    await page.evaluate(() => document.fonts.load('14px "JetBrains Mono"'));
    return page;
  };
  const page = await open(1);
  let list = '';
  for (let i = 0; i < uniq.length; i++) {
    const name = String(i).padStart(4, '0') + '.png';
    await page.evaluate(draw, { rows: parse(uniq[i].text), cols: +COLS, nrows: +ROWS });
    await page.locator('#c').screenshot({ path: path.join(out, name) });
    const next = i + 1 < uniq.length ? uniq[i + 1].t : end;
    list += `file '${name}'\nduration ${((next - uniq[i].t) / 1000).toFixed(3)}\n`;
  }
  list += `file '${String(uniq.length - 1).padStart(4, '0')}.png'\n`;
  fs.writeFileSync(path.join(out, 'list.txt'), list);
  // the still: the whole window at the start, twice as sharp
  const hi = await open(2);
  await hi.evaluate(draw, { rows: parse(uniq[0].text), cols: +COLS, nrows: +ROWS });
  await hi.locator('#c').screenshot({ path: still });
  console.log(`${uniq.length} frames, ${(end / 1000).toFixed(1)} s`);
  await browser.close();
})();
