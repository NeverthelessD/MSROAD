// 형광펜 (1.5.0) — 편집 · 인쇄에서 악보 위에 자유롭게 칠하기
//
// 저장 모양 (세트 JSON 안):
//   악보에 그은 줄  = item.hl = [{ c, w, o, p }]   p = [u0,v0,u1,v1,…] 악보 그림 전체 자리(box) 안의 비율(0~1),
//                                                 w = 굵기 ÷ box 폭  → 악보를 옮기거나 · 크기를 바꾸거나 · 잘라도 그 자리에 그대로
//   페이지 빈 곳의 줄 = page.hl = [{ c, w, o, p }]  p = mm, w = mm
//   c = 색 이름(y g b r p), o = 투명도(0.15~0.8)
// 화면: 페이지마다 SVG 한 장(악보 줄은 그 악보의 보이는 칸 안으로 잘라요).
// 인쇄 · PDF · 한글: 줄 묶음마다 투명 PNG(150dpi)로 그려서 그림 op 로 보내요 → 엔진은 고칠 것 없음.

export const HL_COLORS = [
  { k: 'y', name: '노랑', hex: '#FFD43B' },
  { k: 'g', name: '초록', hex: '#51CF66' },
  { k: 'b', name: '파랑', hex: '#4DABF7' },
  { k: 'r', name: '빨강', hex: '#FF6B6B' },
  { k: 'p', name: '보라', hex: '#B197FC' },
];
export const hlHex = (c) => (HL_COLORS.find((x) => x.k === c) || HL_COLORS[0]).hex;
export const HL_W = { min: 2, max: 20, def: 8 };      // 굵기 mm (페이지 기준)
export const HL_O = { min: 15, max: 80, def: 40 };    // 투명도 %

const r4 = (v) => Math.round(v * 10000) / 10000;
const r1 = (v) => Math.round(v * 10) / 10;

// 그리던 점(mm) → 저장 모양
export function makeStroke(ptsMM, { c, wMM, o }, pl) {
  if (pl) {
    const b = pl.box;
    const p = [];
    for (const q of ptsMM) p.push(r4((q.x - b.x) / b.w), r4((q.y - b.y) / b.h));
    return { c, w: r4(wMM / b.w), o, p };
  }
  const p = [];
  for (const q of ptsMM) p.push(r1(q.x), r1(q.y));
  return { c, w: r1(wMM), o, p };
}

// 저장 모양 → 페이지 mm 의 점 · 굵기
export function strokeMM(st, pl) {
  const pts = [];
  if (pl) {
    const b = pl.box;
    for (let i = 0; i + 1 < st.p.length; i += 2) pts.push({ x: b.x + st.p[i] * b.w, y: b.y + st.p[i + 1] * b.h });
    return { pts, w: st.w * b.w };
  }
  for (let i = 0; i + 1 < st.p.length; i += 2) pts.push({ x: st.p[i], y: st.p[i + 1] });
  return { pts, w: st.w };
}

// 부드러운 선: 점 사이 가운데를 지나는 곡선
export function pathD(pts) {
  if (!pts.length) return '';
  const f = (v) => Math.round(v * 100) / 100;
  if (pts.length === 1) return `M${f(pts[0].x)} ${f(pts[0].y)}l0.01 0`;
  let d = `M${f(pts[0].x)} ${f(pts[0].y)}`;
  for (let i = 1; i < pts.length - 1; i++) {
    const mx = (pts[i].x + pts[i + 1].x) / 2, my = (pts[i].y + pts[i + 1].y) / 2;
    d += `Q${f(pts[i].x)} ${f(pts[i].y)} ${f(mx)} ${f(my)}`;
  }
  const L = pts[pts.length - 1];
  return d + `L${f(L.x)} ${f(L.y)}`;
}
function tracePath(ctx, pts) {
  ctx.beginPath();
  ctx.moveTo(pts[0].x, pts[0].y);
  if (pts.length === 1) { ctx.lineTo(pts[0].x + 0.01, pts[0].y); return; }
  for (let i = 1; i < pts.length - 1; i++) {
    const mx = (pts[i].x + pts[i + 1].x) / 2, my = (pts[i].y + pts[i + 1].y) / 2;
    ctx.quadraticCurveTo(pts[i].x, pts[i].y, mx, my);
  }
  ctx.lineTo(pts[pts.length - 1].x, pts[pts.length - 1].y);
}

// 악보가 실제로 보이는 자리 (칸 ∩ 그림) — 형광펜은 이 안에만 보여요
export function visRect(pl) {
  if (!pl || !pl.clip) return null;
  const a = pl.clip, b = pl.vis || pl.clip;
  const x0 = Math.max(a.x, b.x), y0 = Math.max(a.y, b.y);
  const x1 = Math.min(a.x + a.w, b.x + b.w), y1 = Math.min(a.y + a.h, b.y + b.h);
  return x1 - x0 > 0.1 && y1 - y0 > 0.1 ? { x: x0, y: y0, w: x1 - x0, h: y1 - y0 } : null;
}

// 한 페이지의 줄 묶음: [{ clip(mm|null), strokes:[{pts,w,c,o,owner,idx}] }]
export function hlGroups(page, placeOf) {
  const groups = [];
  for (const it of page.items || []) {
    if (!it.hl?.length) continue;
    const pl = placeOf(it);
    const clip = visRect(pl);
    if (!clip) continue;
    groups.push({ clip, strokes: it.hl.map((st, idx) => ({ ...strokeMM(st, pl), c: st.c, o: st.o, owner: it, idx })) });
  }
  if (page.hl?.length) groups.push({ clip: null, strokes: page.hl.map((st, idx) => ({ ...strokeMM(st, null), c: st.c, o: st.o, owner: null, idx })) });
  return groups;
}

let clipSeq = 0;
const SVGNS = 'http://www.w3.org/2000/svg';
// 화면용 SVG (페이지 전체, mm 좌표)
export function hlSVG(page, W, H, k, placeOf) {
  const groups = hlGroups(page, placeOf);
  if (!groups.length) return null;
  const svg = document.createElementNS(SVGNS, 'svg');
  svg.setAttribute('class', 'hl');
  svg.setAttribute('width', W * k);
  svg.setAttribute('height', H * k);
  svg.setAttribute('viewBox', `0 0 ${W} ${H}`);
  svg.setAttribute('aria-hidden', 'true');
  let html = '';
  for (const g of groups) {
    let attr = '';
    if (g.clip) {
      const id = 'hlc' + (++clipSeq);
      html += `<clipPath id="${id}"><rect x="${g.clip.x}" y="${g.clip.y}" width="${g.clip.w}" height="${g.clip.h}"/></clipPath>`;
      attr = ` clip-path="url(#${id})"`;
    }
    html += `<g${attr} fill="none" stroke-linecap="round" stroke-linejoin="round">` +
      g.strokes.map((s) => `<path d="${pathD(s.pts)}" stroke="${hlHex(s.c)}" stroke-width="${Math.round(s.w * 100) / 100}" stroke-opacity="${s.o}"/>`).join('') + '</g>';
  }
  svg.innerHTML = html;
  return svg;
}

// 인쇄 · PDF · 한글용: 줄 묶음마다 투명 PNG 그림 op
export function hlOps(page, W, H, placeOf, dpi = 150) {
  const ops = [];
  const pxmm = dpi / 25.4;
  for (const g of hlGroups(page, placeOf)) {
    let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
    for (const s of g.strokes) for (const q of s.pts) {
      x0 = Math.min(x0, q.x - s.w / 2); y0 = Math.min(y0, q.y - s.w / 2);
      x1 = Math.max(x1, q.x + s.w / 2); y1 = Math.max(y1, q.y + s.w / 2);
    }
    const lim = g.clip || { x: 0, y: 0, w: W, h: H };
    x0 = Math.max(x0, lim.x); y0 = Math.max(y0, lim.y);
    x1 = Math.min(x1, lim.x + lim.w); y1 = Math.min(y1, lim.y + lim.h);
    if (x1 - x0 < 0.2 || y1 - y0 < 0.2) continue;
    const cw = Math.min(6000, Math.max(1, Math.round((x1 - x0) * pxmm)));
    const ch = Math.min(6000, Math.max(1, Math.round((y1 - y0) * pxmm)));
    const cv = document.createElement('canvas');
    cv.width = cw; cv.height = ch;
    const ctx = cv.getContext('2d');
    ctx.scale(cw / (x1 - x0), ch / (y1 - y0));
    ctx.translate(-x0, -y0);
    ctx.lineCap = 'round'; ctx.lineJoin = 'round';
    for (const s of g.strokes) {
      if (!s.pts.length) continue;
      ctx.globalAlpha = s.o;
      ctx.strokeStyle = hlHex(s.c);
      ctx.lineWidth = s.w;
      tracePath(ctx, s.pts);
      ctx.stroke();
    }
    ops.push({ type: 'image', data: cv.toDataURL('image/png').split(',')[1], box: [x0, y0, x1 - x0, y1 - y0] });
  }
  return ops;
}

// 지우개: 점(mm)에서 r 안에 닿는 줄
function segDist(p, a, b) {
  const dx = b.x - a.x, dy = b.y - a.y;
  const L = dx * dx + dy * dy;
  let t = L ? ((p.x - a.x) * dx + (p.y - a.y) * dy) / L : 0;
  t = Math.max(0, Math.min(1, t));
  return Math.hypot(p.x - (a.x + t * dx), p.y - (a.y + t * dy));
}
export function hitStrokes(page, placeOf, p, r) {
  const hits = [];
  for (const g of hlGroups(page, placeOf)) {
    if (g.clip && (p.x < g.clip.x - r || p.y < g.clip.y - r || p.x > g.clip.x + g.clip.w + r || p.y > g.clip.y + g.clip.h + r)) continue;
    for (const s of g.strokes) {
      const lim = s.w / 2 + r;
      const pts = s.pts;
      let hit = pts.length === 1 && Math.hypot(p.x - pts[0].x, p.y - pts[0].y) <= lim;
      for (let i = 1; !hit && i < pts.length; i++) if (segDist(p, pts[i - 1], pts[i]) <= lim) hit = true;
      if (hit) hits.push({ owner: s.owner, idx: s.idx });
    }
  }
  return hits;
}

// 사용자가 고른 펜 (이 컴퓨터에 기억)
export function loadPen() {
  let v = {};
  try { v = JSON.parse(localStorage.getItem('msroad-pen') || '{}') || {}; } catch { /* */ }
  const c = HL_COLORS.some((x) => x.k === v.c) ? v.c : 'y';
  const w = Number.isFinite(v.w) ? Math.max(HL_W.min, Math.min(HL_W.max, v.w)) : HL_W.def;
  const o = Number.isFinite(v.o) ? Math.max(HL_O.min, Math.min(HL_O.max, v.o)) : HL_O.def;
  return { c, w, o, tool: 'draw' };
}
export function savePen(P) {
  try { localStorage.setItem('msroad-pen', JSON.stringify({ c: P.c, w: P.w, o: P.o })); } catch { /* */ }
}
