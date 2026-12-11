"use strict";
// The office: the team as people in a small office building, drawn the way
// an architect would show it. Walls are cut at 1.2 m so you look into the
// rooms from above, with windows on the outside walls, glass fronts on the
// meeting room and the manager's office, wood, carpet, stone and concrete
// floors, furniture at human scale, and soft sun and sky light with
// shadows. Each agent walks to the room that fits what it is doing (the
// server decides the room, from the table in office.go), sits down and
// works there. Drag to turn, scroll or pinch to zoom, hover or tap a person
// for one line about what it is doing.
//
// No library: plain WebGL with one shader, a shadow map and simple shapes.
// It stays light enough for a tab that is open all day: one event stream,
// frames only while someone walks or the camera moves, a couple of frames a
// second while people sit and work, and the shadows redrawn only when
// someone has moved.
(() => {
  if (typeof pages === "undefined") return;
  const PI = Math.PI;

  // The building, in world units of 2 cm: x across (20 m), z from back to
  // front (12.4 m), y up. Outside walls 30 cm, partitions 12 cm, walls cut
  // at 1.2 m. Four rooms behind a 1.6 m corridor and four in front of it.
  const BW = 1000, BD = 620, EXT = 15, PART = 3, CUT = 60;
  const HALL = { z0: 258, z1: 332 }, LANE = 295;
  const LAYOUT = [
    ["library", 0, true], ["planning", 1, true], ["meeting", 2, true], ["manager", 3, true],
    ["workshop", 0, false], ["desk", 1, false], ["mail", 2, false], ["lounge", 3, false],
  ];
  const ROOMS = {};
  const COL = (BW - 2 * EXT) / 4;
  for (const [id, k, top] of LAYOUT) {
    const x0 = EXT + COL * k + (k ? PART : 0), x1 = EXT + COL * (k + 1) - (k < 3 ? PART : 0);
    const z0 = top ? EXT : HALL.z1 + PART, z1 = top ? HALL.z0 - PART : BD - EXT;
    ROOMS[id] = { id, x: x0, z: z0, w: x1 - x0, d: z1 - z0, top, cx: (x0 + x1) / 2, doorX: x0 + 58 };
  }
  const NAMES = { library: "Library", planning: "Planning room", meeting: "Meeting room", manager: "Manager's office",
    workshop: "Workshop", desk: "Desks", mail: "Mail room", lounge: "Lounge" };
  const GLASS_FRONT = { meeting: true, manager: true };

  // Materials: 0 plain, 1 wood planks, 2 carpet, 3 stone tiles, 4 concrete,
  // 5 glass. The shader draws the pattern from the world position.
  const WOOD = 1, CARPET = 2, STONE = 3, CONCRETE = 4;
  const FLOOR = {
    library: [WOOD, [0.76, 0.64, 0.5]], planning: [WOOD, [0.76, 0.64, 0.5]], meeting: [CARPET, [0.5, 0.54, 0.58]],
    manager: [WOOD, [0.56, 0.44, 0.34]], workshop: [CONCRETE, [0.68, 0.67, 0.65]], desk: [WOOD, [0.76, 0.64, 0.5]],
    mail: [STONE, [0.8, 0.79, 0.76]], lounge: [CARPET, [0.66, 0.62, 0.58]],
  };
  const K = {
    plaster: [0.93, 0.92, 0.9], poche: [0.24, 0.24, 0.25], alu: [0.4, 0.42, 0.45], white: [0.94, 0.94, 0.92],
    black: [0.16, 0.16, 0.17], oak: [0.72, 0.6, 0.46], walnut: [0.46, 0.35, 0.27], screen: [0.12, 0.14, 0.17],
    leaf: [0.33, 0.5, 0.3], leaf2: [0.4, 0.57, 0.33], pot: [0.9, 0.89, 0.86], paper: [0.97, 0.97, 0.95],
    card: [0.74, 0.6, 0.44], stone: [0.83, 0.81, 0.78], paving: [0.7, 0.69, 0.66], bark: [0.42, 0.33, 0.25],
    grey: [0.55, 0.57, 0.6], sage: [0.56, 0.63, 0.56], navy: [0.29, 0.34, 0.44], clay: [0.72, 0.5, 0.4], sand: [0.82, 0.76, 0.64],
    books: [[0.6, 0.38, 0.32], [0.32, 0.42, 0.52], [0.8, 0.76, 0.66], [0.42, 0.52, 0.42], [0.88, 0.86, 0.8], [0.3, 0.3, 0.33]],
    notes: [[0.98, 0.86, 0.45], [0.66, 0.83, 0.96], [0.97, 0.72, 0.78], [0.74, 0.88, 0.68]],
  };
  const hex = s => { const m = /^#?([0-9a-f]{6})$/i.exec(String(s).trim()); return m ? [0, 2, 4].map(i => parseInt(m[1].slice(i, i + 2), 16) / 255) : null; };
  const mix = (a, b, t) => a.map((v, i) => v + (b[i] - v) * t);

  // Each agent gets a shirt colour, a skin tone, trousers and a hair style
  // from its name, so the same agent looks the same every day.
  const COLOURS = ["#4C7DFF", "#E8833A", "#2FA57A", "#B05BE0", "#E2547A", "#1FA3C4", "#C9A227", "#6B7A8F", "#D9534F", "#5A9E3A"];
  const SKIN = ["#F2D3B3", "#E0B48C", "#C68E5E", "#9C6A43", "#6E4A2F"];
  const HAIR = ["#2B2118", "#5A3B22", "#9A6A3A", "#D9B26F", "#3A3A3A", "#B8432F"];
  const TROUSERS = [[0.22, 0.23, 0.26], [0.2, 0.25, 0.36], [0.58, 0.53, 0.44], [0.33, 0.35, 0.33]];
  const hash = (str, seed) => {
    let x = seed >>> 0;
    for (const c of str) x = Math.imul(x ^ c.codePointAt(0), 2654435761) >>> 0;
    return x;
  };
  function looks(names) {
    const taken = new Set(), out = {};
    for (const n of [...names].sort()) {
      let i = hash(n, 7) % COLOURS.length;
      for (let k = 0; k < COLOURS.length && taken.has(i); k++) i = (i + 1) % COLOURS.length;
      taken.add(i);
      out[n] = { colour: COLOURS[i], skin: SKIN[hash(n, 11) % SKIN.length], hair: HAIR[hash(n, 13) % HAIR.length],
        trousers: TROUSERS[hash(n, 19) % TROUSERS.length], style: hash(n, 17) % 3 };
    }
    return out;
  }

  // Geometry: position, normal, colour and material per vertex, in chunks
  // that fit 16-bit indices. at() places what follows at (x, z), turned by a.
  class Geo {
    constructor() { this.chunks = []; this.mat = 0; this.tf = null; this.next(); }
    next() { this.c = { v: [], i: [] }; this.chunks.push(this.c); }
    need(n) { if (this.c.v.length / 10 + n > 65000) this.next(); }
    at(x, z, a, fn) { const old = this.tf; this.tf = { x, z, c: Math.cos(a), s: Math.sin(a) }; fn(); this.tf = old; }
    vert(x, y, z, nx, ny, nz, c) {
      const t = this.tf;
      if (t) { [x, z] = [t.x + t.c * x + t.s * z, t.z - t.s * x + t.c * z]; [nx, nz] = [t.c * nx + t.s * nz, -t.s * nx + t.c * nz]; }
      this.c.v.push(x, y, z, nx, ny, nz, c[0], c[1], c[2], this.mat);
      return this.c.v.length / 10 - 1;
    }
    quad(a, b, c, d) { this.c.i.push(a, b, c, a, c, d); }
    face(n, pts, c) { this.quad(...pts.map(p => this.vert(p[0], p[1], p[2], n[0], n[1], n[2], c))); }
    // A box from (x0, y0, z0) to (x1, y1, z1); the underside is never seen.
    box(x0, y0, z0, x1, y1, z1, c, top) {
      this.need(20);
      this.face([0, 1, 0], [[x0, y1, z0], [x1, y1, z0], [x1, y1, z1], [x0, y1, z1]], top || c);
      this.face([0, 0, 1], [[x0, y0, z1], [x1, y0, z1], [x1, y1, z1], [x0, y1, z1]], c);
      this.face([0, 0, -1], [[x0, y0, z0], [x1, y0, z0], [x1, y1, z0], [x0, y1, z0]], c);
      this.face([1, 0, 0], [[x1, y0, z0], [x1, y1, z0], [x1, y1, z1], [x1, y0, z1]], c);
      this.face([-1, 0, 0], [[x0, y0, z0], [x0, y1, z0], [x0, y1, z1], [x0, y0, z1]], c);
    }
    cyl(cx, cz, y0, y1, rx, rz, c, seg = 16) {
      this.need(seg * 3 + 4);
      const ring = [];
      for (let s = 0; s <= seg; s++) {
        const a = s / seg * PI * 2, co = Math.cos(a), si = Math.sin(a);
        ring.push([this.vert(cx + co * rx, y0, cz + si * rz, co, 0, si, c), this.vert(cx + co * rx, y1, cz + si * rz, co, 0, si, c),
          this.vert(cx + co * rx, y1, cz + si * rz, 0, 1, 0, c)]);
      }
      const mid = this.vert(cx, y1, cz, 0, 1, 0, c);
      for (let s = 0; s < seg; s++) {
        this.quad(ring[s][0], ring[s + 1][0], ring[s + 1][1], ring[s][1]);
        this.c.i.push(mid, ring[s][2], ring[s + 1][2]);
      }
    }
    sphere(cx, cy, cz, r, c, sy = 1, lat = 8, lon = 14) {
      this.need((lat + 1) * (lon + 1));
      const base = this.c.v.length / 10;
      for (let a = 0; a <= lat; a++) {
        const th = a / lat * PI;
        for (let b = 0; b <= lon; b++) {
          const ph = b / lon * PI * 2, nx = Math.sin(th) * Math.cos(ph), ny = Math.cos(th), nz = Math.sin(th) * Math.sin(ph);
          this.vert(cx + r * nx, cy + r * ny * sy, cz + r * nz, nx, ny, nz, c);
        }
      }
      for (let a = 0; a < lat; a++) for (let b = 0; b < lon; b++) {
        const i = base + a * (lon + 1) + b;
        this.quad(i, i + lon + 1, i + lon + 2, i + 1);
      }
    }
  }

  // Matrices, column-major.
  const sub = (a, b) => [a[0] - b[0], a[1] - b[1], a[2] - b[2]];
  const cross = (a, b) => [a[1] * b[2] - a[2] * b[1], a[2] * b[0] - a[0] * b[2], a[0] * b[1] - a[1] * b[0]];
  const dot = (a, b) => a[0] * b[0] + a[1] * b[1] + a[2] * b[2];
  const norm = a => { const l = Math.hypot(...a) || 1; return a.map(v => v / l); };
  const perspective = (fy, asp, n, f) => { const t = 1 / Math.tan(fy / 2), nf = 1 / (n - f); return [t / asp, 0, 0, 0, 0, t, 0, 0, 0, 0, (f + n) * nf, -1, 0, 0, 2 * f * n * nf, 0]; };
  const ortho = (l, r, b, t, n, f) => [2 / (r - l), 0, 0, 0, 0, 2 / (t - b), 0, 0, 0, 0, -2 / (f - n), 0, -(r + l) / (r - l), -(t + b) / (t - b), -(f + n) / (f - n), 1];
  function lookAt(e, c) {
    const z = norm(sub(e, c)), x = norm(cross([0, 1, 0], z)), y = cross(z, x);
    return [x[0], y[0], z[0], 0, x[1], y[1], z[1], 0, x[2], y[2], z[2], 0, -dot(x, e), -dot(y, e), -dot(z, e), 1];
  }
  function mul(a, b) {
    const o = new Array(16);
    for (let c = 0; c < 4; c++) for (let r = 0; r < 4; r++) o[c * 4 + r] = a[r] * b[c * 4] + a[4 + r] * b[c * 4 + 1] + a[8 + r] * b[c * 4 + 2] + a[12 + r] * b[c * 4 + 3];
    return o;
  }
  const T = (x, y, z) => [1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, x, y, z, 1];
  const RY = a => { const c = Math.cos(a), s = Math.sin(a); return [c, 0, -s, 0, 0, 1, 0, 0, s, 0, c, 0, 0, 0, 0, 1]; };
  const RX = a => { const c = Math.cos(a), s = Math.sin(a); return [1, 0, 0, 0, 0, c, s, 0, 0, -s, c, 0, 0, 0, 0, 1]; };
  const xform = (m, p) => [0, 1, 2, 3].map(r => m[r] * p[0] + m[4 + r] * p[1] + m[8 + r] * p[2] + m[12 + r]);
  const IDENTITY = T(0, 0, 0);

  // One shader for everything: sun and sky light, soft shadows from a
  // shadow map, and the floor patterns. Glass is drawn last, see-through.
  const VS = `attribute vec3 aP; attribute vec3 aN; attribute vec3 aC; attribute float aM;
uniform mat4 uVP; uniform mat4 uM; uniform mat4 uLVP;
varying vec3 vW; varying vec3 vN; varying vec3 vC; varying float vM; varying vec4 vL;
void main() {
  vec4 w = uM * vec4(aP, 1.0);
  vW = w.xyz; vN = (uM * vec4(aN, 0.0)).xyz; vC = aC; vM = aM; vL = uLVP * w;
  gl_Position = uVP * w;
}`;
  const FS = `#ifdef GL_FRAGMENT_PRECISION_HIGH
precision highp float;
#else
precision mediump float;
#endif
uniform sampler2D uShadow; uniform vec3 uSun; uniform vec3 uEye; uniform float uAlpha; uniform float uTexel; uniform float uExposure;
varying vec3 vW; varying vec3 vN; varying vec3 vC; varying float vM; varying vec4 vL;
float h(vec2 p) { return fract(sin(dot(p, vec2(12.9898, 78.233))) * 43758.5453); }
float unpack(vec4 c) { return dot(c, vec4(1.0, 1.0 / 255.0, 1.0 / 65025.0, 1.0 / 16581375.0)); }
float lit() {
  vec3 p = vL.xyz / vL.w * 0.5 + 0.5;
  if (p.x < 0.0 || p.x > 1.0 || p.y < 0.0 || p.y > 1.0 || p.z > 1.0) return 1.0;
  float s = 0.0;
  for (int x = -1; x <= 1; x++) for (int y = -1; y <= 1; y++)
    s += step(p.z - 0.0035, unpack(texture2D(uShadow, p.xy + vec2(float(x), float(y)) * uTexel * 1.6)));
  return s / 9.0;
}
void main() {
  vec3 n = normalize(vN), a = vC;
  float m = vM;
  if (m > 4.5) {
    vec3 v = normalize(uEye - vW);
    float fr = pow(1.0 - abs(dot(n, v)), 3.0);
    gl_FragColor = vec4(mix(vec3(0.74, 0.84, 0.88), vec3(1.0), fr * 0.5) * uExposure, uAlpha + fr * 0.3);
    return;
  }
  if (m > 0.5 && m < 1.5) {
    float row = floor(vW.z / 10.0), along = vW.x + h(vec2(row, 3.0)) * 110.0, seg = floor(along / 110.0), tone = h(vec2(row, seg));
    a *= (0.93 + 0.1 * tone) * (0.98 + 0.02 * sin(along * 0.6 + tone * 30.0));
    if (fract(vW.z / 10.0) < 0.06 || fract(along / 110.0) < 0.006) a *= 0.94;
  } else if (m > 1.5 && m < 2.5) {
    a *= 0.95 + 0.07 * h(floor(vW.xz * 1.7));
  } else if (m > 2.5 && m < 3.5) {
    vec2 t = vW.xz / 30.0, f = fract(t);
    a *= (f.x < 0.025 || f.y < 0.025) ? 0.88 : 0.96 + 0.05 * h(floor(t));
  } else if (m > 3.5) {
    a *= 0.94 + 0.05 * h(floor(vW.xz / 16.0)) + 0.03 * h(floor(vW.xz * 1.4));
  }
  float ndl = max(dot(n, uSun), 0.0);
  float sh = ndl > 0.0 ? lit() : 0.0;
  vec3 sky = mix(vec3(0.44, 0.43, 0.42), vec3(0.62, 0.64, 0.68), n.y * 0.5 + 0.5);
  vec3 col = a * (sky + vec3(1.0, 0.95, 0.87) * 0.6 * ndl * sh) * uExposure;
  gl_FragColor = vec4(pow(col, vec3(0.92)), 1.0);
}`;
  const SVS = `attribute vec3 aP; uniform mat4 uLVP; uniform mat4 uM; void main() { gl_Position = uLVP * uM * vec4(aP, 1.0); }`;
  const SFS = `precision highp float;
void main() {
  vec4 e = fract(gl_FragCoord.z * vec4(1.0, 255.0, 65025.0, 16581375.0));
  gl_FragColor = e - e.yzww * vec4(1.0 / 255.0, 1.0 / 255.0, 1.0 / 255.0, 0.0);
}`;

  // Furniture, at human scale (a desk is 75 cm high, a chair seat 45 cm).
  // Each piece is built facing +z at the origin and placed with at().
  function taskChair(g, fabric) {
    g.cyl(0, 0, 1, 2.5, 11, 11, K.black, 10);
    g.cyl(0, 0, 2.5, 19, 1.3, 1.3, K.alu, 6);
    g.box(-11, 19, -11, 11, 23, 11, fabric);
    g.box(-10, 25, -16, 10, 49, -13, fabric);
    g.box(-1.5, 19, -15, 1.5, 26, -12, K.black);
  }
  function sideChair(g, fabric, wood) {
    for (const [x, z] of [[-9, -9], [9, -9], [-9, 9], [9, 9]]) g.box(x - 1, 0, z - 1, x + 1, 21, z + 1, wood);
    g.box(-10.5, 21, -10.5, 10.5, 23.5, 10.5, fabric);
    g.box(-10.5, 23.5, -11.5, 10.5, 44, -9.5, wood);
  }
  function stool(g) {
    g.cyl(0, 0, 0, 1.5, 9, 9, K.black, 10);
    g.cyl(0, 0, 1.5, 31, 1.2, 1.2, K.alu, 6);
    g.cyl(0, 0, 12, 13.2, 7, 7, K.alu, 10);
    g.cyl(0, 0, 31, 34, 8.5, 8.5, K.oak, 12);
  }
  function armchair(g, fabric) {
    g.box(-18, 3, -16, 18, 20, 16, fabric);
    g.box(-18, 3, -18, 18, 42, -11, fabric);
    g.box(-18, 3, -16, -13, 30, 16, fabric); g.box(13, 3, -16, 18, 30, 16, fabric);
    g.box(-13, 20, -11, 13, 23, 15, mix(fabric, [1, 1, 1], 0.12));
    for (const x of [-15, 15]) for (const z of [-13, 13]) g.box(x - 1, 0, z - 1, x + 1, 3, z + 1, K.walnut);
  }
  function sofa(g, w, fabric) {
    g.box(-w / 2, 3, -20, w / 2, 19, 20, fabric);
    g.box(-w / 2, 3, -22, w / 2, 42, -12, fabric);
    g.box(-w / 2, 3, -20, -w / 2 + 7, 30, 20, fabric); g.box(w / 2 - 7, 3, -20, w / 2, 30, 20, fabric);
    const n = Math.round((w - 14) / 34), cw = (w - 14) / n;
    for (let i = 0; i < n; i++) g.box(-w / 2 + 7 + i * cw + 0.8, 19, -12, -w / 2 + 7 + (i + 1) * cw - 0.8, 22, 19, mix(fabric, [1, 1, 1], 0.1));
    for (const x of [-w / 2 + 3, w / 2 - 3]) for (const z of [-18, 18]) g.box(x - 1, 0, z - 1, x + 1, 3, z + 1, K.walnut);
  }
  // A table: top from (x0, z0) to (x1, z1) at height ht, on four legs.
  function table(g, x0, z0, x1, z1, ht, top, leg) {
    g.box(x0, ht - 2, z0, x1, ht, z1, top);
    for (const x of [x0 + 3, x1 - 5]) for (const z of [z0 + 3, z1 - 5]) g.box(x, 0, z, x + 2, ht - 2, z + 2, leg);
  }
  // A desk in front of a seat: top, side frames, screen, keyboard.
  function desk(g) {
    g.box(-35, 35.5, 12, 35, 37.5, 47, K.white);
    for (const x of [-33, 31]) { g.box(x, 0, 14, x + 2, 35.5, 16, K.alu); g.box(x, 0, 43, x + 2, 35.5, 45, K.alu); g.box(x, 33, 14, x + 2, 35.5, 45, K.alu); }
    g.box(-1.5, 37.5, 39, 1.5, 44, 41, K.alu);
    g.box(-15, 42, 40, 15, 59, 41.6, K.screen);
    g.box(-9, 37.5, 22, 9, 38.3, 28, K.grey);
    g.box(14, 37.5, 26, 17, 41, 29, K.white);
  }
  function shelf(g, w, ht, books) {
    g.box(-w / 2, 0, -10, w / 2, ht, -8.5, K.oak);
    g.box(-w / 2, 0, -10, -w / 2 + 1.5, ht, 10, K.oak); g.box(w / 2 - 1.5, 0, -10, w / 2, ht, 10, K.oak);
    const rows = Math.floor(ht / 18);
    for (let r = 0; r <= rows; r++) g.box(-w / 2 + 1.5, r * (ht - 1.5) / rows, -8.5, w / 2 - 1.5, r * (ht - 1.5) / rows + 1.5, 10, K.oak);
    if (!books) return;
    for (let r = 0; r < rows; r++) {
      let x = -w / 2 + 2.5;
      const y = r * (ht - 1.5) / rows + 1.5, room = (ht - 1.5) / rows - 3;
      for (let b = 0; x < w / 2 - 6; b++) {
        const bw = 2 + ((b * 7 + r * 3) % 4), bh = room * (0.7 + ((b * 5 + r) % 4) * 0.08);
        if ((b + r) % 9 !== 4) g.box(x, y, -7, x + bw, y + bh, 7, K.books[(b * 3 + r * 2) % 6]);
        x += bw + 0.3;
      }
    }
  }
  function plant(g, ht) {
    g.cyl(0, 0, 0, ht * 0.35, 7, 7, K.pot, 12);
    g.sphere(0, ht * 0.62, 0, ht * 0.28, K.leaf, 1.1, 6, 10);
    g.sphere(4, ht * 0.8, -3, ht * 0.2, K.leaf2, 1.1, 6, 10);
  }
  function lamp(g) { g.cyl(0, 0, 0, 1.5, 9, 9, K.black, 10); g.cyl(0, 0, 1.5, 72, 0.8, 0.8, K.black, 6); g.cyl(0, 0, 66, 80, 10, 10, K.paper, 14); }

  // The rooms' furniture and the seats in them: [x, z, facing, pose], pose
  // one of chair, sofa, stool or stand. Facing 0 looks to the front (+z).
  function furnish(g, R, deskCount) {
    const { x, z, w, d, cx } = R, seats = [];
    const at = (px, pz, a, fn) => g.at(px, pz, a, () => fn(g));
    const fwd = a => [Math.sin(a), Math.cos(a)];
    const sitChair = (px, pz, a, kind, fabric) => {
      const [fx, fz] = fwd(a), off = kind === "task" ? 8 : 4; // the chair's back just behind the sitter
      at(px + fx * off, pz + fz * off, a, g => kind === "task" ? taskChair(g, fabric) : sideChair(g, fabric, K.oak));
      seats.push([px, pz, a, "chair"]);
    };
    const sitStool = (px, pz, a) => { at(px, pz, a, stool); seats.push([px, pz, a, "stool"]); };
    const stand = (px, pz, a) => seats.push([px, pz, a, "stand"]);
    switch (R.id) {
      case "library": {
        at(x + w - 11, z + 62, -PI / 2, g => shelf(g, 100, 90, true));
        at(x + w - 11, z + 164, -PI / 2, g => shelf(g, 100, 90, true));
        table(g, x + 20, z + 4, x + 160, z + 30, 37.5, K.oak, K.oak);
        for (const px of [x + 45, x + 90, x + 135]) sitChair(px, z + 48, PI, "side", K.sage);
        table(g, cx - 70, z + 110, cx + 20, z + 155, 37.5, K.oak, K.walnut);
        for (const px of [cx - 47, cx - 3]) { sitChair(px, z + 95, 0, "side", K.sage); sitChair(px, z + 170, PI, "side", K.sage); }
        at(x + 22, z + 22, 0, g => plant(g, 55));
        break;
      }
      case "planning": {
        g.box(x + 18, 0, z + 2, x + w - 50, 37, z + 22, K.white);
        at(cx, z + 62, 0, g => {
          for (const lx of [-50, 48]) { g.box(lx, 0, -1, lx + 2, 96, 1, K.alu); g.box(lx - 6, 0, -8, lx + 8, 2, 8, K.alu); }
          g.box(-50, 34, -1.5, 50, 96, 1.5, K.alu, K.alu);
          g.box(-48, 36, 1.5, 48, 94, 2.2, K.paper);
          for (let i = 0; i < 18; i++) g.box(-42 + (i % 6) * 14, 80 - Math.floor(i / 6) * 13, 2.2, -32 + (i % 6) * 14, 89 - Math.floor(i / 6) * 13, 2.8, K.notes[(i * 5) % 4]);
          g.box(-30, 33, 1.5, 30, 35, 6, K.alu);
        });
        stand(cx - 30, z + 98, PI); stand(cx + 28, z + 102, PI);
        table(g, cx - 40, z + 150, cx + 40, z + 190, 52, K.oak, K.black);
        for (const px of [cx - 20, cx + 20]) { sitStool(px, z + 136, 0); sitStool(px, z + 204, PI); }
        at(x + w - 24, z + 22, 0, g => plant(g, 65));
        break;
      }
      case "meeting": {
        table(g, cx - 75, z + 95, cx + 75, z + 150, 37.5, K.white, K.alu);
        for (const px of [cx - 48, cx, cx + 48]) { sitChair(px, z + 80, 0, "side", K.navy); sitChair(px, z + 165, PI, "side", K.navy); }
        sitChair(cx - 93, z + 122, PI / 2, "side", K.navy); sitChair(cx + 93, z + 122, -PI / 2, "side", K.navy);
        at(x + 12, z + 122, PI / 2, g => { g.box(-20, 0, -6, 20, 2, 6, K.black); g.box(-1.5, 2, -1.5, 1.5, 52, 1.5, K.alu); g.box(-32, 50, -1, 32, 86, 1.5, K.screen); });
        g.box(x + 60, 0, z + 2, x + w - 20, 37, z + 20, K.walnut);
        at(x + w - 22, z + 200, 0, g => plant(g, 60));
        break;
      }
      case "manager": {
        at(cx + 10, z + 38, 0, g => taskChair(g, K.black));
        table(g, cx - 35, z + 52, cx + 55, z + 92, 37.5, K.walnut, K.black);
        g.box(cx - 5, 37.5, z + 56, cx + 25, 54, z + 57.5, K.screen);
        g.box(x + 30, 0, z + 2, x + w - 30, 37, z + 20, K.walnut);
        for (const px of [cx - 15, cx + 35]) { at(px, z + 118, PI, g => armchair(g, K.clay)); seats.push([px, z + 123, PI, "sofa"]); }
        at(x + w - 24, z + 172, -PI / 2, g => sofa(g, 90, K.grey));
        seats.push([x + w - 18, z + 155, -PI / 2, "sofa"], [x + w - 18, z + 190, -PI / 2, "sofa"]);
        table(g, x + w - 82, z + 152, x + w - 52, z + 192, 20, K.walnut, K.walnut);
        at(x + 11, z + 80, PI / 2, g => shelf(g, 110, 90, true));
        stand(cx + 5, z + 160, PI);
        at(x + w - 22, z + 30, 0, g => plant(g, 70));
        break;
      }
      case "workshop": {
        for (const bz of [z + 95, z + 185]) {
          table(g, x + 40, bz, x + 150, bz + 40, 46, [0.6, 0.58, 0.55], K.alu);
          g.box(x + 56, 46, bz + 30, x + 84, 63, bz + 31.5, K.screen);
          g.box(x + 100, 46, bz + 12, x + 124, 56, bz + 28, [0.62, 0.22, 0.2]);
          g.box(x + 128, 46, bz + 8, x + 140, 50, bz + 20, K.card);
          stand(x + 70, bz - 14, 0); stand(x + 118, bz - 14, 0);
        }
        stand(x + 70, z + 245, PI); stand(x + 118, z + 245, PI);
        for (const rz of [z + 24, z + 58]) {
          g.box(x + w - 40, 0, rz, x + w - 8, 100, rz + 32, K.black);
          for (let l = 0; l < 9; l++) g.box(x + w - 41, 12 + l * 9, rz + 4, x + w - 40, 14 + l * 9, rz + 8 + (l % 3) * 6, [0.35, 0.85, 0.55]);
        }
        g.box(x + w - 28, 0, z + 150, x + w, 45, z + 245, [0.42, 0.45, 0.5], [0.55, 0.57, 0.6]);
        break;
      }
      case "desk": {
        const n = Math.max(deskCount, 4), cols = n > 8 ? 3 : 2, per = cols * 2, rows = Math.ceil(n / per);
        const span = cols === 3 ? 72 : 80, top = z + 95, bottom = z + d - 80, pitch = rows > 1 ? (bottom - top) / (rows - 1) : 0;
        for (let i = 0; i < n; i++) {
          const pod = Math.floor(i / per), k = i % per, col = Math.floor(k / 2), north = k % 2 === 0;
          const px = cx + (col - (cols - 1) / 2) * span, pz = rows > 1 ? top + pod * pitch : (top + bottom) / 2;
          const a = north ? 0 : PI, sz = north ? pz - 50 : pz + 50;
          at(px, sz, a, desk);
          sitChair(px, sz, a, "task", K.grey);
          if (north) g.box(px - 35, 37.5, pz - 1, px + 35, 50, pz + 1, K.sage);
        }
        at(x + w - 20, z + d - 22, 0, g => plant(g, 75));
        at(x + 20, z + d - 22, 0, g => plant(g, 60));
        break;
      }
      case "mail": {
        at(x + 11, z + 120, PI / 2, g => {
          g.box(-60, 0, -10, 60, 90, 10, K.oak);
          for (let r = 0; r < 6; r++) for (let c = 0; c < 8; c++) {
            const bx = -57 + c * 14.4, by = 4 + r * 14.4;
            g.box(bx, by, 9, bx + 13, by + 13, 10.5, mix(K.oak, [0, 0, 0], 0.35));
            if ((r * 8 + c) % 3 === 0) g.box(bx + 2, by + 1, 8, bx + 11, by + 9, 11, K.paper);
          }
        });
        stand(x + 42, z + 95, -PI / 2); stand(x + 42, z + 150, -PI / 2);
        at(x + w - 11, z + 130, -PI / 2, g => {
          shelf(g, 120, 80, false);
          for (let r = 0; r < 4; r++) for (let b = 0; b < 4; b++) if ((r + b) % 3) g.box(-55 + b * 28, r * 19.6 + 1.5, -7, -35 + b * 28, r * 19.6 + 13, 8, K.card);
        });
        table(g, cx - 50, z + 125, cx + 60, z + 170, 37.5, K.white, K.alu);
        g.box(cx - 30, 37.5, z + 135, cx - 12, 38.5, z + 150, K.paper);
        g.box(cx + 20, 37.5, z + 132, cx + 44, 50, z + 152, K.card);
        for (const px of [cx - 25, cx + 35]) { sitChair(px, z + 110, 0, "side", K.sand); sitChair(px, z + 185, PI, "side", K.sand); }
        g.box(x + w - 62, 0, z + d - 40, x + w - 30, 48, z + d - 10, K.white, [0.6, 0.62, 0.65]);
        break;
      }
      case "lounge": {
        g.box(x, 0, z + 60, x + 26, 45, z + 200, K.white, K.stone);
        g.box(x + 4, 45, z + 80, x + 18, 64, z + 96, K.black);
        g.box(x + 6, 45, z + 140, x + 20, 46, z + 165, K.alu);
        sitStool(x + 40, z + 110, -PI / 2); sitStool(x + 40, z + 170, -PI / 2);
        g.mat = CARPET; g.box(cx - 50, 0.5, z + 110, cx + 80, 0.9, z + d - 20, [0.78, 0.74, 0.68]); g.mat = 0;
        at(cx + 15, z + d - 26, PI, g => sofa(g, 115, K.sage));
        for (const px of [cx - 22, cx + 15, cx + 52]) seats.push([px, z + d - 20, PI, "sofa"]);
        table(g, cx - 10, z + d - 100, cx + 40, z + d - 72, 20, K.oak, K.oak);
        for (const px of [cx - 20, cx + 52]) { at(px, z + 140, 0, g => armchair(g, K.clay)); seats.push([px, z + 135, 0, "sofa"]); }
        at(cx + 85, z + d - 30, 0, lamp);
        at(x + w - 22, z + 30, 0, g => plant(g, 80));
        at(x + 45, z + d - 22, 0, g => plant(g, 55));
        break;
      }
    }
    return seats;
  }

  // A seat for the n-th person in a room: its own seats first, then
  // standing spots over the room's floor for a crowd.
  function seatFor(R, n) {
    if (n < R.seats.length) return R.seats[n];
    const k = n - R.seats.length, cols = 5;
    return [R.x + 30 + (k % cols) * ((R.w - 60) / (cols - 1)), R.top ? R.z + R.d - 60 - Math.floor(k / cols) * 30 : R.z + 60 + Math.floor(k / cols) * 30, 0, "stand"];
  }
  function roomAt(px, pz) {
    for (const R of Object.values(ROOMS)) if (px >= R.x - 4 && px <= R.x + R.w + 4 && pz >= R.z - 4 && pz <= R.z + R.d + 4) return R;
    return null;
  }
  // Out through the room's door to the corridor, and in through the next.
  const exitVia = (R, lane) => [[R.doorX, R.top ? R.z + R.d - 30 : R.z + 30], [R.doorX, lane]];
  function path(from, to, R, lane) {
    const here = roomAt(from[0], from[1]);
    if (here && here.id === R.id) return [to];
    const pts = [];
    if (here) pts.push(...exitVia(here, lane));
    else pts.push([from[0], lane]);
    pts.push(...exitVia(R, lane).reverse(), to);
    return pts;
  }

  // The building: site, floors, walls cut at 1.2 m with a dark cut face,
  // windows, glass fronts, doors, furniture, and trees outside.
  function building(deskCount) {
    const g = new Geo(), glass = new Geo();
    glass.mat = 5;
    g.mat = STONE; g.box(-60, -1, -60, BW + 60, 0, BD + 60, K.paving); g.mat = 0;
    g.box(0, 0, 0, BW, 0.3, BD, K.plaster);
    g.mat = STONE; g.box(EXT, 0, HALL.z0, BW - EXT, 0.6, HALL.z1, K.stone); g.mat = 0;
    const wall = (x0, z0, x1, z1, y0 = 0, y1 = CUT) => g.box(x0, y0, z0, x1, y1, z1, K.plaster, K.poche);
    const pane = (x0, z0, x1, z1, y0, y1) => glass.box(x0, y0, z0, x1, y1, z1, [1, 1, 1]);
    // A run of wall along x (alongX) or z, from a0 to a1, with openings
    // [from, to, sill]: a sill of 0 is a door or a full glass front.
    function run(alongX, a0, a1, b0, b1, openings, glassFront) {
      const seg = (s0, s1, y0, y1) => alongX ? wall(s0, b0, s1, b1, y0, y1) : wall(b0, s0, b1, s1, y0, y1);
      const frame = (s0, s1, y0, y1) => alongX ? g.box(s0, y0, b0, s1, y1, b1, K.alu) : g.box(b0, y0, s0, b1, y1, s1, K.alu);
      const glassPane = (s0, s1, y0, y1) => { const m = (b0 + b1) / 2; if (alongX) pane(s0, m - 0.4, s1, m + 0.4, y0, y1); else pane(m - 0.4, s0, m + 0.4, s1, y0, y1); };
      let at = a0;
      for (const [o0, o1, sill, door] of [...openings].sort((p, q) => p[0] - q[0])) {
        if (o0 > at) glassFront ? glassRun(at, o0) : seg(at, o0, 0, CUT);
        if (sill > 0) {
          seg(o0, o1, 0, sill);
          frame(o0, o1, sill, sill + 1.5);
          const n = Math.max(1, Math.round((o1 - o0) / 60));
          for (let i = 0; i <= n; i++) { const m = o0 + (o1 - o0) * i / n; frame(m - 1, m + 1, sill, CUT); }
          glassPane(o0, o1, sill + 1.5, CUT);
        } else if (door === "glass") {
          frame(o0, o0 + 2, 0, CUT); frame(o1 - 2, o1, 0, CUT); frame(o0, o1, 0, 1);
          glassPane(o0 + 2, (o0 + o1) / 2 - 0.5, 1, CUT); glassPane((o0 + o1) / 2 + 0.5, o1 - 2, 1, CUT);
        }
        at = Math.max(at, o1);
      }
      if (at < a1) glassFront ? glassRun(at, a1) : seg(at, a1, 0, CUT);
      function glassRun(s0, s1) {
        frame(s0, s1, 0, 3);
        const n = Math.max(1, Math.round((s1 - s0) / 55));
        for (let i = 0; i <= n; i++) { const m = s0 + (s1 - s0) * i / n; frame(Math.max(s0, m - 1), Math.min(s1, m + 1), 0, CUT); }
        glassPane(s0, s1, 3, CUT);
      }
    }
    const tops = Object.values(ROOMS).filter(R => R.top), bottoms = Object.values(ROOMS).filter(R => !R.top);
    const win = R => [R.x + 28, R.x + R.w - 28, 42];
    run(true, 0, BW, 0, EXT, tops.map(win));
    run(true, 0, BW, BD - EXT, BD, bottoms.map(win));
    const side = (R, s) => [R.z + 30, R.z + R.d - 30, s];
    run(false, EXT, BD - EXT, 0, EXT, [side(ROOMS.library, 42), side(ROOMS.workshop, 42), [HALL.z0 + 8, HALL.z1 - 8, 0, "glass"]]);
    run(false, EXT, BD - EXT, BW - EXT, BW, [side(ROOMS.manager, 42), side(ROOMS.lounge, 42), [HALL.z0 + 10, HALL.z1 - 10, 30]]);
    // Partitions: along the corridor (glass in front of the meeting room
    // and the manager's office), and between rooms.
    for (const R of Object.values(ROOMS)) {
      const zz = R.top ? [R.z + R.d, R.z + R.d + 2 * PART] : [R.z - 2 * PART, R.z];
      const x0 = R.x - (R.x > EXT ? PART : 0), x1 = R.x + R.w + (R.x + R.w < BW - EXT ? PART : 0);
      run(true, x0, x1, zz[0], zz[1], [[R.doorX - 25, R.doorX + 25, 0, GLASS_FRONT[R.id] ? "glass" : ""]], GLASS_FRONT[R.id]);
      if (R.x + R.w < BW - EXT) wall(R.x + R.w, R.z, R.x + R.w + 2 * PART, R.z + R.d);
      // An ordinary door stands open into the room.
      if (!GLASS_FRONT[R.id]) {
        const hz = R.top ? R.z + R.d : R.z, dz = R.top ? -48 : 48;
        g.box(R.doorX - 25, 0, Math.min(hz, hz + dz), R.doorX - 22.5, CUT - 0.5, Math.max(hz, hz + dz), K.white, [0.8, 0.8, 0.78]);
      }
      g.mat = FLOOR[R.id][0];
      g.box(R.x, 0, R.z, R.x + R.w, 0.5, R.z + R.d, FLOOR[R.id][1]);
      g.mat = 0;
      R.seats = furnish(g, R, deskCount);
    }
    for (const [tx, tz, r] of [[110, -34, 24], [430, -38, 30], [800, -34, 26], [-34, 140, 22], [BW + 34, 470, 24]]) {
      g.cyl(tx, tz, 0, 60, 3, 3, K.bark, 8);
      g.sphere(tx, 78, tz, r, K.leaf, 1.05, 7, 12);
      g.sphere(tx + r * 0.4, 92, tz - r * 0.3, r * 0.7, K.leaf2, 1.05, 6, 10);
    }
    g.at(BW - EXT - 18, HALL.z0 + 14, 0, () => plant(g, 60));
    return { g, glass };
  }

  // A person, built at the hip facing +z: body, arms, head and hair. The
  // legs are separate meshes, so they can walk and sit.
  function personGeo(look) {
    const g = new Geo(), shirt = mix(hex(look.colour), [1, 1, 1], 0.18), skin = hex(look.skin), hair = hex(look.hair), tr = look.trousers;
    g.cyl(0, 0, -2, 4, 8.8, 5.4, tr, 14);
    g.cyl(0, 0, 3, 25, 9.4, 5.6, shirt, 16);
    g.sphere(-7.6, 23, 0, 4.4, shirt, 1, 6, 10); g.sphere(7.6, 23, 0, 4.4, shirt, 1, 6, 10);
    for (const sx of [-11.4, 11.4]) { g.cyl(sx, 0.5, 4.5, 24, 2.4, 2.4, shirt, 8); g.sphere(sx, 3.2, 0.5, 2.5, skin, 1.1, 5, 8); }
    g.cyl(0, 0, 25, 29.5, 2.6, 2.6, skin, 8);
    g.sphere(0, 34.5, 0.4, 5.8, skin, 1.12);
    g.sphere(0, 36.4, -0.9, 6.1, hair, 1.0);
    if (look.style === 1) g.box(-5.6, 27.5, -6.4, 5.6, 37, -2.4, hair);
    if (look.style === 2) g.sphere(0, 42, -3.6, 3.2, hair);
    return g;
  }
  function legGeo(tr) {
    const thigh = new Geo(), shin = new Geo();
    thigh.cyl(0, 0, -22, 0, 3.6, 3.6, tr, 10); thigh.sphere(0, -22, 0, 3.3, tr, 1, 5, 8);
    shin.cyl(0, 0, -20.5, 0, 2.9, 2.9, tr, 10); shin.box(-2.9, -22.5, -3, 2.9, -20, 6.5, K.black);
    return [thigh, shin];
  }
  const HIP = { chair: 24, sofa: 22, stool: 34, stand: 44.5 };

  // Bubble icons over people who are working, one per room.
  const GLYPH = {
    library: ["M8 8a4 4 0 1 0 0.01 0", "M11 11l4 4"], workshop: ["M4 14l6-6", "M10 8a3 3 0 1 0 3-3", "M3 15l1 1"],
    planning: ["M4 4h10v10H4z", "M7 8h5", "M7 11h4"], meeting: ["M3 5h8v5H6l-3 3z", "M13 8h3v5l-2-1h-1"],
    manager: ["M7 6a2.5 2.5 0 1 1 3.5 2.3c-1 .5-1.5 1-1.5 2", "M9 13v.5"], mail: ["M3 5h12v9H3z", "M3 5l6 5l6-5"],
    desk: ["M5 10h.5", "M9 10h.5", "M13 10h.5"],
  };
  const SVGNS = "http://www.w3.org/2000/svg";
  function glyph(room) {
    const svg = document.createElementNS(SVGNS, "svg");
    svg.setAttribute("viewBox", "0 0 18 18");
    for (const d of GLYPH[room] || GLYPH.desk) {
      const p = document.createElementNS(SVGNS, "path");
      p.setAttribute("d", d);
      svg.append(p);
    }
    return svg;
  }

  pages.office = view => {
    view.className = "office-page";
    const abort = new AbortController();
    const stops = [];
    onLeave(() => { abort.abort(); for (const f of stops) { try { f(); } catch {} } });

    const SPEED = 150, DWELL = 2500, WORK_BEAT = 450;
    const people = {}, meshes = new Map(); // agent name -> its state, its meshes
    let roster = [], rooms = [], built = "", pinned = "";
    let raf = 0, last = 0, beat = 0, shadowDirty = true;
    let prog = null, sprog = null, loc = {}, sloc = {}, scene = [], glassMesh = [], fbo = null, shadowTex = null, SM = 2048;

    const status = h("span", { class: "badge" }, "Connecting");
    const reset = h("button", { type: "button", class: "btn small" }, "Reset view");
    const canvas = h("canvas", { class: "office3d", tabindex: 0, role: "img", "aria-label": "The office building in 3D. The list below says who is where." });
    const labels = h("div", { class: "o-labels", "aria-hidden": "true" });
    const tip = h("div", { class: "office-tip", hidden: true });
    const floor = h("div", { class: "office-floor" }, canvas, labels, tip);
    const who = h("div", { class: "lines" });
    const key = h("div", { class: "office-key" });
    view.append(
      h("div", { class: "panel" },
        h("div", { class: "cardhead" }, h("h3", {}, "Your team at work"), reset, status),
        h("p", { class: "small muted" }, "Each person walks to the room that fits what they are doing. Drag to turn, scroll or pinch to zoom, and hover or tap someone to see what they are on."),
        floor),
      h("div", { class: "office-below" },
        h("div", { class: "panel" }, h("h3", {}, "Who is where"), who),
        h("details", { class: "panel" }, h("summary", {}, "What the rooms mean"), key)));

    // WebGL, or the list alone when the browser can't draw 3D.
    const gl = canvas.getContext("webgl", { antialias: true, alpha: true, powerPreference: "low-power" });
    function upload(geo) {
      return geo.chunks.filter(c => c.i.length).map(c => {
        const vb = gl.createBuffer(), ib = gl.createBuffer();
        gl.bindBuffer(gl.ARRAY_BUFFER, vb);
        gl.bufferData(gl.ARRAY_BUFFER, new Float32Array(c.v), gl.STATIC_DRAW);
        gl.bindBuffer(gl.ELEMENT_ARRAY_BUFFER, ib);
        gl.bufferData(gl.ELEMENT_ARRAY_BUFFER, new Uint16Array(c.i), gl.STATIC_DRAW);
        return { vb, ib, n: c.i.length };
      });
    }
    function free(list) { if (prog) for (const m of list || []) { gl.deleteBuffer(m.vb); gl.deleteBuffer(m.ib); } }
    let L = loc; // the attribute and uniform locations of the program in use
    function draw(list, m) {
      for (const mesh of list) {
        gl.bindBuffer(gl.ARRAY_BUFFER, mesh.vb);
        gl.vertexAttribPointer(L.aP, 3, gl.FLOAT, false, 40, 0);
        if (L === loc) {
          gl.vertexAttribPointer(L.aN, 3, gl.FLOAT, false, 40, 12);
          gl.vertexAttribPointer(L.aC, 3, gl.FLOAT, false, 40, 24);
          gl.vertexAttribPointer(L.aM, 1, gl.FLOAT, false, 40, 36);
        }
        gl.bindBuffer(gl.ELEMENT_ARRAY_BUFFER, mesh.ib);
        gl.uniformMatrix4fv(L.uM, false, m);
        gl.drawElements(gl.TRIANGLES, mesh.n, gl.UNSIGNED_SHORT, 0);
      }
    }
    function program(vs, fs, attrs, unis) {
      const sh = (type, src) => { const s = gl.createShader(type); gl.shaderSource(s, src); gl.compileShader(s); return s; };
      const p = gl.createProgram();
      gl.attachShader(p, sh(gl.VERTEX_SHADER, vs));
      gl.attachShader(p, sh(gl.FRAGMENT_SHADER, fs));
      gl.linkProgram(p);
      const l = {};
      for (const a of attrs) l[a] = gl.getAttribLocation(p, a);
      for (const u of unis) l[u] = gl.getUniformLocation(p, u);
      return [p, l];
    }
    function setup() {
      [prog, loc] = program(VS, FS, ["aP", "aN", "aC", "aM"], ["uVP", "uM", "uLVP", "uShadow", "uSun", "uEye", "uAlpha", "uTexel", "uExposure"]);
      [sprog, sloc] = program(SVS, SFS, ["aP"], ["uLVP", "uM"]);
      SM = Math.min(window.innerWidth < 640 ? 1024 : 2048, gl.getParameter(gl.MAX_TEXTURE_SIZE));
      shadowTex = gl.createTexture();
      gl.bindTexture(gl.TEXTURE_2D, shadowTex);
      gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, SM, SM, 0, gl.RGBA, gl.UNSIGNED_BYTE, null);
      for (const [k, v] of [[gl.TEXTURE_MIN_FILTER, gl.NEAREST], [gl.TEXTURE_MAG_FILTER, gl.NEAREST], [gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE], [gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE]]) gl.texParameteri(gl.TEXTURE_2D, k, v);
      const depth = gl.createRenderbuffer();
      gl.bindRenderbuffer(gl.RENDERBUFFER, depth);
      gl.renderbufferStorage(gl.RENDERBUFFER, gl.DEPTH_COMPONENT16, SM, SM);
      fbo = gl.createFramebuffer();
      gl.bindFramebuffer(gl.FRAMEBUFFER, fbo);
      gl.framebufferTexture2D(gl.FRAMEBUFFER, gl.COLOR_ATTACHMENT0, gl.TEXTURE_2D, shadowTex, 0);
      gl.framebufferRenderbuffer(gl.FRAMEBUFFER, gl.DEPTH_ATTACHMENT, gl.RENDERBUFFER, depth);
      gl.bindFramebuffer(gl.FRAMEBUFFER, null);
      gl.enable(gl.DEPTH_TEST);
      built = "";
      scene = []; glassMesh = [];
      meshes.clear();
      shadowDirty = true;
    }
    if (!gl) {
      floor.textContent = "";
      floor.append(h("div", { class: "empty" }, "This browser can't draw the 3D office. The list below shows who is where."));
    } else {
      setup();
      canvas.addEventListener("webglcontextlost", e => { e.preventDefault(); prog = null; });
      canvas.addEventListener("webglcontextrestored", () => { setup(); rebuild(); });
      stops.push(() => gl.getExtension("WEBGL_lose_context")?.loseContext());
    }

    // The sun, from the back left and high, and the box its shadows cover.
    const SUN = norm([-0.55, 1.15, -0.5]);
    const lightVP = (() => {
      const c = [BW / 2, 0, BD / 2], view = lookAt([c[0] + SUN[0] * 2000, SUN[1] * 2000, c[2] + SUN[2] * 2000], c);
      let lo = [Infinity, Infinity, Infinity], hi = [-Infinity, -Infinity, -Infinity];
      for (const x of [-70, BW + 70]) for (const y of [0, 130]) for (const z of [-70, BD + 70]) {
        const p = xform(view, [x, y, z]);
        lo = lo.map((v, i) => Math.min(v, p[i])); hi = hi.map((v, i) => Math.max(v, p[i]));
      }
      return mul(ortho(lo[0], hi[0], lo[1], hi[1], -hi[2] - 10, -lo[2] + 10), view);
    })();

    // The camera orbits the building, a little to one side, the way an
    // architect's view is set up. On a narrow screen it starts turned so the
    // long side runs down the screen.
    const cam = { yaw: -0.34, pitch: 0.84, dist: 0, fit: 1, home: -0.34, homePitch: 0.84, off: [0, 0], narrow: false };
    let W = 1, H = 1, vp = IDENTITY, eye = [0, 0, 0];
    const FOV = 0.62, TARGET = [BW / 2, 10, BD / 2 + 10];
    function viewAt(yaw, pitch, dist) {
      const c = Math.cos(pitch);
      const e = [TARGET[0] + Math.sin(yaw) * c * dist, TARGET[1] + Math.sin(pitch) * dist, TARGET[2] + Math.cos(yaw) * c * dist];
      // off moves the picture so the building sits in the middle of it.
      return [mul(T(-cam.off[0], -cam.off[1], 0), mul(perspective(FOV, W / H, 20, 8000), lookAt(e, TARGET))), e];
    }
    // The distance at which the whole building just fits, and the shift
    // that centres it.
    function fitDistance(yaw, pitch) {
      let d = 2000;
      cam.off = [0, 0];
      for (let i = 0; i < 8; i++) {
        const [m] = viewAt(yaw, pitch, d);
        let lo = [Infinity, Infinity], hi = [-Infinity, -Infinity];
        for (const x of [-30, BW + 30]) for (const y of [0, 60]) for (const z of [-30, BD + 30]) {
          const p = xform(m, [x, y, z]), q = [p[0] / p[3], p[1] / p[3]];
          lo = lo.map((v, k) => Math.min(v, q[k])); hi = hi.map((v, k) => Math.max(v, q[k]));
        }
        cam.off = [cam.off[0] + (lo[0] + hi[0]) / 2, cam.off[1] + (lo[1] + hi[1]) / 2];
        d *= Math.max(hi[0] - lo[0], hi[1] - lo[1]) / 2 / 0.95;
      }
      return d;
    }
    function resize() {
      const dpr = Math.min(window.devicePixelRatio || 1, 2);
      W = floor.clientWidth || 1;
      const narrow = W < 640;
      H = Math.round(Math.min(Math.max(W * (narrow ? 1.2 : 0.58), 340), window.innerHeight * 0.74));
      canvas.style.height = H + "px";
      canvas.width = Math.round(W * dpr);
      canvas.height = Math.round(H * dpr);
      const home = narrow ? PI / 2 - 0.3 : -0.34, homePitch = narrow ? 1.02 : 0.84;
      if (home !== cam.home) { cam.yaw += home - cam.home; cam.home = home; }
      if (homePitch !== cam.homePitch) { cam.pitch += homePitch - cam.homePitch; cam.homePitch = homePitch; }
      cam.narrow = narrow;
      const fit = fitDistance(cam.home, cam.homePitch);
      cam.dist = cam.dist ? cam.dist * fit / cam.fit : fit;
      cam.fit = fit;
      invalidate();
    }
    function project(x, y, z) {
      const p = xform(vp, [x, y, z]);
      return p[3] <= 0 ? null : [(p[0] / p[3] + 1) / 2 * W, (1 - p[1] / p[3]) / 2 * H];
    }

    // Turning and zooming: drag, wheel, pinch. A short press is a tap.
    const touches = new Map();
    let press = null, pinch = 0;
    canvas.addEventListener("pointerdown", e => {
      try { canvas.setPointerCapture(e.pointerId); } catch {}
      touches.set(e.pointerId, [e.clientX, e.clientY]);
      press = touches.size === 1 ? { x: e.clientX, y: e.clientY, t: performance.now(), moved: false } : null;
      if (touches.size === 2) { const [a, b] = [...touches.values()]; pinch = Math.hypot(a[0] - b[0], a[1] - b[1]); }
    });
    canvas.addEventListener("pointermove", e => {
      const prev = touches.get(e.pointerId);
      if (!prev) { hover(e); return; }
      touches.set(e.pointerId, [e.clientX, e.clientY]);
      if (touches.size === 2) {
        const [a, b] = [...touches.values()], dd = Math.hypot(a[0] - b[0], a[1] - b[1]);
        if (pinch && dd) zoom(pinch / dd);
        pinch = dd;
        return;
      }
      const dx = e.clientX - prev[0], dy = e.clientY - prev[1];
      if (press && Math.hypot(e.clientX - press.x, e.clientY - press.y) > 6) press.moved = true;
      if (press?.moved) {
        cam.yaw -= dx * 0.007;
        cam.pitch = Math.min(1.45, Math.max(0.25, cam.pitch + dy * 0.005));
        canvas.classList.add("grabbing");
        invalidate();
      }
    });
    const release = e => {
      touches.delete(e.pointerId);
      canvas.classList.remove("grabbing");
      if (touches.size < 2) pinch = 0;
      if (e.type === "pointerup" && press && !press.moved && performance.now() - press.t < 600) tap(e);
      press = null;
    };
    canvas.addEventListener("pointerup", release);
    canvas.addEventListener("pointercancel", release);
    canvas.addEventListener("pointerleave", () => { if (!pinned) hideTip(); });
    canvas.addEventListener("wheel", e => { e.preventDefault(); zoom(Math.exp(e.deltaY * 0.0012)); }, { passive: false });
    function zoom(f) { cam.dist = Math.min(cam.fit * 1.8, Math.max(cam.fit * 0.25, cam.dist * f)); invalidate(); }
    reset.addEventListener("click", () => { cam.yaw = cam.home; cam.pitch = cam.homePitch; cam.dist = cam.fit; invalidate(); });

    // The building and everyone's meshes, for this team.
    function rebuild() {
      if (!gl || !prog) return;
      const names = roster.map(a => a.name);
      free(scene); free(glassMesh);
      for (const m of meshes.values()) { free(m.body); free(m.thigh); free(m.shin); }
      meshes.clear();
      const b = building(names.length);
      scene = upload(b.g); glassMesh = upload(b.glass);
      const look = looks(names);
      for (const n of names) {
        const [thigh, shin] = legGeo(look[n].trousers);
        meshes.set(n, { body: upload(personGeo(look[n])), thigh: upload(thigh), shin: upload(shin) });
      }
      built = names.join("\n");
      for (const el of labels.querySelectorAll(".o-room")) el.remove();
      for (const R of Object.values(ROOMS)) {
        const area = Math.round(R.w * R.d * 0.0004);
        R.sign = h("div", { class: "o-room" }, h("b", {}, NAMES[R.id]), h("span", {}, `${area} m²`));
        labels.append(R.sign);
      }
      shadowDirty = true;
      invalidate();
    }

    // Placing people. Each agent has a target seat; walkers follow a path
    // of points at a steady pace; someone who just sat down stays a moment
    // before the next move, so quick tool calls don't make them sprint.
    function place(a, idx, n, first) {
      const R = ROOMS[a.room] || ROOMS.desk;
      const seat = R.id === "desk" ? R.seats[idx] || seatFor(R, idx) : seatFor(R, n);
      let p = people[a.name];
      if (!p) {
        const tag = h("div", { class: "o-name" }, a.display || a.name);
        const bubble = h("div", { class: "o-bubble" });
        labels.append(tag, bubble);
        p = people[a.name] = { pos: [seat[0], seat[1]], pts: [], room: R.id, seat, arrived: 0, timer: 0, wantKey: "", idx, step: 0, ang: seat[2] || 0, tag, bubble, glyphRoom: "" };
        first = true;
      }
      p.info = a;
      p.idx = idx;
      p.want = R.id;
      p.wantN = n;
      if (p.glyphRoom !== a.room) { p.glyphRoom = a.room; p.bubble.textContent = ""; p.bubble.append(glyph(a.room)); }
      const key = R.id + ":" + seat[0] + "," + seat[1];
      if (first) {
        Object.assign(p, { pos: [seat[0], seat[1]], seat, room: R.id, pts: [], arrived: performance.now() - DWELL, wantKey: key, ang: seat[2] || 0 });
        clearTimeout(p.timer);
        shadowDirty = true;
        return;
      }
      if (key === p.wantKey) return; // already there, on the way, or about to go
      p.wantKey = key;
      clearTimeout(p.timer);
      const here = p.room + ":" + p.seat[0] + "," + p.seat[1];
      if (key === here && !p.pts.length) return; // a planned move was called off
      const go = () => {
        p.timer = 0;
        const lane = LANE + ((p.idx % 3) - 1) * 16;
        p.pts = path(p.pos, [seat[0], seat[1]], R, lane);
        p.room = R.id;
        p.seat = seat;
        invalidate();
      };
      const wait = DWELL - (performance.now() - p.arrived);
      if (!p.pts.length && wait > 0) p.timer = setTimeout(go, wait);
      else go();
    }
    stops.push(() => { for (const p of Object.values(people)) clearTimeout(p.timer); });

    // A person's parts as matrices: body at the hip, two thighs, two shins.
    function pose(p, t) {
      const walking = p.pts.length > 0, kind = walking ? "stand" : p.seat[3] || "stand";
      const working = !walking && p.info && p.info.room !== "lounge";
      const phase = p.step / 11 * PI;
      let hip = HIP[kind];
      if (walking) hip += Math.abs(Math.cos(phase)) * 1.2;
      const nod = working && kind !== "stand" && (Math.floor(t / WORK_BEAT) + p.idx) % 2 ? 0.08 : 0;
      const base = mul(T(p.pos[0], hip, p.pos[1]), RY(p.ang));
      const body = nod ? mul(base, RX(nod)) : base;
      const parts = [];
      for (const side of [-1, 1]) {
        let th = 0, kn = 0;
        if (kind !== "stand") { th = -PI / 2; kn = PI / 2; }
        else if (walking) { th = 0.42 * Math.sin(phase) * side; kn = 0.5 * Math.max(0, Math.sin(phase + PI / 2) * side); }
        const thigh = mul(mul(base, T(side * 4.4, 0, 0)), RX(th));
        parts.push(thigh, mul(mul(thigh, T(0, -22, 0)), RX(kn)));
      }
      return { body, parts, working, walking };
    }
    function drawPeople(t, shadowPass) {
      for (const [name, p] of Object.entries(people)) {
        const m = meshes.get(name);
        if (!m) continue;
        const q = pose(p, t);
        draw(m.body, q.body);
        draw(m.thigh, q.parts[0]); draw(m.shin, q.parts[1]); draw(m.thigh, q.parts[2]); draw(m.shin, q.parts[3]);
        if (shadowPass) continue;
        const foot = project(p.pos[0], 0, p.pos[1]), head = project(p.pos[0], HIP[q.walking ? "stand" : p.seat[3] || "stand"] + 50, p.pos[1]);
        p.screen = project(p.pos[0], HIP[q.walking ? "stand" : p.seat[3] || "stand"] + 20, p.pos[1]);
        p.tag.hidden = !foot;
        if (foot) p.tag.style.transform = `translate(${foot[0].toFixed(1)}px, ${(foot[1] + 6).toFixed(1)}px) translate(-50%, 0)`;
        p.bubble.hidden = !q.working || !head;
        if (q.working && head) p.bubble.style.transform = `translate(${head[0].toFixed(1)}px, ${head[1].toFixed(1)}px) translate(-50%, -100%)`;
      }
    }

    // Drawing. Frames run while someone walks or turns, or the camera moves;
    // while people sit and work, a frame every WORK_BEAT. The shadow map is
    // redrawn only when someone has moved.
    function invalidate() { if (!raf && gl && !document.hidden) raf = requestAnimationFrame(frame); }
    function frame(t) {
      raf = 0;
      if (!prog || !scene.length) return;
      const gap = last ? (t - last) / 1000 : 0, dt = gap > 2 ? Infinity : Math.min(0.1, gap);
      last = t;
      let busy = false, anyWork = false;
      for (const p of Object.values(people)) {
        let budget = SPEED * dt;
        while (budget > 0 && p.pts.length) {
          const [tx, tz] = p.pts[0], dx = tx - p.pos[0], dz = tz - p.pos[1], d = Math.hypot(dx, dz);
          if (d > 0.01) p.face = Math.atan2(dx, dz);
          if (d <= budget) { p.pos = [tx, tz]; p.pts.shift(); budget -= d; p.step += d; } else { p.pos = [p.pos[0] + dx / d * budget, p.pos[1] + dz / d * budget]; p.step += budget; budget = 0; }
          if (!p.pts.length) p.arrived = performance.now();
        }
        const want = p.pts.length ? p.face ?? p.ang : (p.seat[2] ?? 0);
        const da = ((want - p.ang + PI * 3) % (PI * 2)) - PI;
        if (Math.abs(da) > 0.01) { p.ang += dt === Infinity ? da : da * Math.min(1, dt * 8); busy = true; } else p.ang = want;
        if (p.pts.length) busy = true;
        if (!p.pts.length && p.info && p.info.room !== "lounge") anyWork = true;
      }
      if (busy) shadowDirty = true;
      // Shadows, from the sun.
      if (shadowDirty) {
        gl.bindFramebuffer(gl.FRAMEBUFFER, fbo);
        gl.viewport(0, 0, SM, SM);
        gl.clearColor(1, 1, 1, 1);
        gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
        gl.useProgram(sprog);
        L = sloc;
        gl.disableVertexAttribArray(loc.aN); gl.disableVertexAttribArray(loc.aC); gl.disableVertexAttribArray(loc.aM);
        gl.enableVertexAttribArray(sloc.aP);
        gl.uniformMatrix4fv(sloc.uLVP, false, lightVP);
        draw(scene, IDENTITY);
        drawPeople(t, true);
        gl.bindFramebuffer(gl.FRAMEBUFFER, null);
        shadowDirty = false;
      }
      // The view.
      gl.viewport(0, 0, canvas.width, canvas.height);
      gl.clearColor(0, 0, 0, 0);
      gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
      gl.useProgram(prog);
      L = loc;
      for (const a of ["aP", "aN", "aC", "aM"]) gl.enableVertexAttribArray(loc[a]);
      [vp, eye] = viewAt(cam.yaw, cam.pitch, cam.dist);
      gl.uniformMatrix4fv(loc.uVP, false, vp);
      gl.uniformMatrix4fv(loc.uLVP, false, lightVP);
      gl.uniform3fv(loc.uSun, SUN);
      gl.uniform3fv(loc.uEye, eye);
      gl.uniform1f(loc.uTexel, 1 / SM);
      gl.uniform1f(loc.uAlpha, 1);
      const dark = document.documentElement.getAttribute("data-theme") === "dark" ||
        (!document.documentElement.getAttribute("data-theme") && window.matchMedia("(prefers-color-scheme: dark)").matches);
      gl.uniform1f(loc.uExposure, dark ? 0.94 : 1);
      gl.activeTexture(gl.TEXTURE0);
      gl.bindTexture(gl.TEXTURE_2D, shadowTex);
      gl.uniform1i(loc.uShadow, 0);
      draw(scene, IDENTITY);
      drawPeople(t, false);
      // Glass last, see-through, without hiding what is behind it.
      gl.enable(gl.BLEND);
      gl.blendFunc(gl.SRC_ALPHA, gl.ONE_MINUS_SRC_ALPHA);
      gl.depthMask(false);
      gl.uniform1f(loc.uAlpha, 0.16);
      draw(glassMesh, IDENTITY);
      gl.depthMask(true);
      gl.disable(gl.BLEND);
      for (const R of Object.values(ROOMS)) {
        if (!R.sign) continue;
        // In a corner of the room, or in its middle on a small screen.
        const at = cam.narrow ? project(R.cx, 1, R.z + R.d / 2) : project(R.x + 14, 1, R.z + 16);
        R.sign.hidden = !at;
        if (at) {
          const sw = R.signW ||= R.sign.offsetWidth; // signs stay inside the canvas
          const x0 = cam.narrow ? at[0] - sw / 2 : at[0];
          R.sign.style.transform = `translate(${Math.max(4, Math.min(W - sw - 4, x0)).toFixed(1)}px, ${Math.max(30, at[1]).toFixed(1)}px) translate(0, -100%)`;
        }
      }
      if (pinned) showTip(pinned);
      clearTimeout(beat);
      if (busy) invalidate();
      else {
        last = 0;
        if (anyWork && !window.matchMedia("(prefers-reduced-motion: reduce)").matches) beat = setTimeout(invalidate, WORK_BEAT - (t % WORK_BEAT) + 5);
      }
    }
    stops.push(() => { cancelAnimationFrame(raf); clearTimeout(beat); });
    const onVisible = () => { if (!document.hidden) invalidate(); };
    document.addEventListener("visibilitychange", onVisible);
    stops.push(() => document.removeEventListener("visibilitychange", onVisible));
    const themed = new MutationObserver(() => invalidate());
    themed.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    stops.push(() => themed.disconnect());
    if (gl) {
      const ro = new ResizeObserver(resize);
      ro.observe(floor);
      stops.push(() => ro.disconnect());
    }

    // Hover, tap and the one line.
    function nearest(e) {
      const b = canvas.getBoundingClientRect(), mx = e.clientX - b.left, my = e.clientY - b.top;
      let best = "", bd = 32;
      for (const [n, p] of Object.entries(people)) {
        if (!p.screen) continue;
        const d = Math.hypot(p.screen[0] - mx, (p.screen[1] - my) * 0.7);
        if (d < bd) { bd = d; best = n; }
      }
      return best;
    }
    function hover(e) {
      if (pinned) return;
      const n = nearest(e);
      canvas.classList.toggle("pointing", !!n);
      if (n) showTip(n); else hideTip();
    }
    function tap(e) { const n = nearest(e); pinned = n && n !== pinned ? n : ""; if (pinned) showTip(pinned); else hideTip(); }
    function line(a) { return !a ? "" : a.task ? `${a.task}: ${a.step}` : a.step; }
    function where(room) { return room === "desk" ? "at its desk" : "in the " + (NAMES[room] || room).toLowerCase(); }
    function showTip(name) {
      const p = people[name];
      if (!p || !p.info) return;
      tip.textContent = "";
      tip.append(h("strong", {}, p.info.display || cap(name)), h("span", { class: "muted small" }, " " + where(p.info.room)), h("div", {}, line(p.info)));
      tip.hidden = false;
      const at = p.screen || [W / 2, H / 2];
      tip.style.left = Math.max(8, Math.min(W - tip.offsetWidth - 8, at[0] - tip.offsetWidth / 2)) + "px";
      tip.style.top = Math.max(4, at[1] - tip.offsetHeight - 40) + "px";
    }
    function hideTip() { tip.hidden = true; }

    function render(v) {
      rooms = v.rooms || [];
      roster = v.agents || [];
      const names = roster.map(a => a.name);
      for (const n of Object.keys(people)) if (!names.includes(n)) { people[n].tag.remove(); people[n].bubble.remove(); delete people[n]; }
      if (gl && prog) {
        if (names.join("\n") !== built) rebuild();
        // Someone who stays in a room keeps their seat; newcomers take the
        // first free one.
        const first = !render.done, taken = {}, seatN = {};
        for (const a of roster) {
          const p = people[a.name];
          if (!first && p && p.want === a.room && a.room !== "desk") {
            (taken[a.room] ||= new Set()).add(p.wantN);
            seatN[a.name] = p.wantN;
          }
        }
        roster.forEach((a, i) => {
          let n = seatN[a.name];
          if (n == null) {
            const used = taken[a.room] ||= new Set();
            for (n = 0; used.has(n); n++);
            used.add(n);
          }
          place(a, i, n, first);
        });
        render.done = true;
        invalidate();
      }
      // The list under the floor says the same in words.
      who.textContent = "";
      if (!roster.length) who.append(h("div", {}, h("span", { class: "what sub" }, "No agents yet.")));
      const colours = looks(names);
      for (const a of roster) {
        const sw = h("span", { class: "swatch" });
        sw.style.background = colours[a.name].colour;
        who.append(h("div", { class: "click", onclick: () => { if (!gl) return; pinned = a.name; showTip(a.name); floor.scrollIntoView({ block: "nearest", behavior: "smooth" }); } },
          sw, h("div", { class: "what" }, h("div", {}, h("strong", {}, a.display || cap(a.name)), " ", h("span", { class: "muted small" }, NAMES[a.room] || a.room)),
            h("div", { class: "sub" }, line(a)))));
      }
      key.textContent = "";
      key.append(h("div", { class: "lines" }, rooms.map(r => h("div", {}, h("div", { class: "what" }, h("div", {}, h("strong", {}, r.name)), h("div", { class: "sub" }, r.about))))));
    }

    stream(() => "office/live", (event, data) => { if (event === "office") render(data); }, abort.signal, on => {
      status.textContent = on ? "Live" : "Reconnecting";
      status.className = "badge " + (on ? "ok" : "warn");
    });
  };
})();
