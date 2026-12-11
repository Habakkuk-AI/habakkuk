"use strict";
// The office: the team as small 3D people on an office floor. Each agent
// walks to the room that fits what it is doing (the server decides the
// room, from the table in office.go), sits down and works there. Drag to
// turn the camera, scroll or pinch to zoom, hover or tap a person for one
// line about what it is doing.
//
// No library: a few hundred lines of WebGL draw boxes, cylinders and
// spheres with one light. It stays light enough for a tab that is open all
// day: one event stream, frames only while someone walks or the camera
// moves, and a couple of frames a second while people sit and work.
(() => {
  if (typeof pages === "undefined") return;

  // The floor plan, in world units: x across, z from back to front, y up.
  // Four rooms behind a corridor and four in front of it.
  const VW = 1000, VD = 620, M = 20, GAP = 10;
  const RW = (VW - 2 * M - 3 * GAP) / 4;
  const TOP = { z: 20, d: 230 }, BOTTOM = { z: 330, d: 270 };
  const HALL = { z: 250, d: 80 };
  const WALL = 20;
  const LAYOUT = [
    ["library", 0, TOP], ["planning", 1, TOP], ["meeting", 2, TOP], ["manager", 3, TOP],
    ["workshop", 0, BOTTOM], ["desk", 1, BOTTOM], ["mail", 2, BOTTOM], ["lounge", 3, BOTTOM],
  ];
  const ROOMS = {};
  for (const [id, col, row] of LAYOUT) {
    const x = M + col * (RW + GAP);
    ROOMS[id] = { id, x, z: row.z, w: RW, d: row.d, top: row === TOP, cx: x + RW / 2 };
  }
  const NAMES = { library: "Library", planning: "Planning room", meeting: "Meeting room", manager: "Manager's office",
    workshop: "Workshop", desk: "Desks", mail: "Mail room", lounge: "Lounge" };
  const TINT = { library: "#4C7DFF", planning: "#FFB020", meeting: "#9B6BFF", manager: "#E2547A",
    workshop: "#E8833A", desk: "#2FA57A", mail: "#1FA3C4", lounge: "#D46BB4" };

  // Colours, from the page's theme.
  const hex = s => { const m = /^#?([0-9a-f]{6})$/i.exec(String(s).trim()); return m ? [0, 2, 4].map(i => parseInt(m[1].slice(i, i + 2), 16) / 255) : null; };
  const mix = (a, b, t) => a.map((v, i) => v + (b[i] - v) * t);
  function palette() {
    const css = n => getComputedStyle(document.documentElement).getPropertyValue(n);
    const bg = hex(css("--bg")) || [0.05, 0.06, 0.08], ink = hex(css("--text")) || [0.93, 0.93, 0.95];
    const dark = bg[0] + bg[1] + bg[2] < 1.5;
    const paper = mix(bg, ink, dark ? 0.1 : 0.02);
    const wood = mix([0.63, 0.44, 0.26], paper, dark ? 0.25 : 0.15);
    return {
      dark, paper, ink,
      base: mix(paper, ink, dark ? 0.06 : 0.1), hall: mix(paper, ink, dark ? 0.12 : 0.05), runner: mix(paper, hex("#FFB020"), 0.22),
      wall: mix(paper, ink, dark ? 0.3 : 0.14), wallTop: mix(paper, ink, dark ? 0.42 : 0.24),
      floor: id => mix(paper, hex(TINT[id]), dark ? 0.2 : 0.16), tint: id => hex(TINT[id]),
      wood, table: mix(wood, [1, 1, 1], 0.18), screen: [0.1, 0.13, 0.18], white: [0.97, 0.96, 0.93],
      leaf: [0.27, 0.58, 0.33], pot: [0.66, 0.42, 0.29], metal: mix(paper, ink, 0.45), slot: mix(paper, ink, 0.2),
      box: [0.79, 0.63, 0.42], led: [0.36, 0.85, 0.56], shadow: mix(paper, [0, 0, 0], dark ? 0.55 : 0.25),
      legs: dark ? [0.2, 0.22, 0.27] : [0.28, 0.3, 0.36],
      books: ["#4C7DFF", "#E2547A", "#2FA57A", "#FFB020"].map(hex), notes: ["#FFD966", "#9FD3FF", "#FFB3C7", "#B7E4A8"].map(hex),
    };
  }

  // Each agent gets a colour, a skin tone and a hair style from its name,
  // so the same agent looks the same every day.
  const COLOURS = ["#4C7DFF", "#E8833A", "#2FA57A", "#B05BE0", "#E2547A", "#1FA3C4", "#C9A227", "#6B7A8F", "#D9534F", "#5A9E3A"];
  const SKIN = ["#F2D3B3", "#E0B48C", "#C68E5E", "#9C6A43", "#6E4A2F"];
  const HAIR = ["#2B2118", "#5A3B22", "#9A6A3A", "#D9B26F", "#3A3A3A", "#B8432F"];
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
      out[n] = { colour: COLOURS[i], skin: SKIN[hash(n, 11) % SKIN.length], hair: HAIR[hash(n, 13) % HAIR.length], style: hash(n, 17) % 3 };
    }
    return out;
  }

  // Geometry: vertices of position, normal and colour, and triangles.
  class Geo {
    constructor() { this.v = []; this.i = []; }
    vert(x, y, z, nx, ny, nz, c) { this.v.push(x, y, z, nx, ny, nz, c[0], c[1], c[2]); return this.v.length / 9 - 1; }
    quad(a, b, c, d) { this.i.push(a, b, c, a, c, d); }
    face(n, pts, c) { this.quad(...pts.map(p => this.vert(p[0], p[1], p[2], n[0], n[1], n[2], c))); }
    // A box from (x0, y0, z0) to (x1, y1, z1); nothing is seen from below.
    box(x0, y0, z0, x1, y1, z1, c, top) {
      this.face([0, 1, 0], [[x0, y1, z0], [x1, y1, z0], [x1, y1, z1], [x0, y1, z1]], top || c);
      this.face([0, 0, 1], [[x0, y0, z1], [x1, y0, z1], [x1, y1, z1], [x0, y1, z1]], c);
      this.face([0, 0, -1], [[x0, y0, z0], [x1, y0, z0], [x1, y1, z0], [x0, y1, z0]], c);
      this.face([1, 0, 0], [[x1, y0, z0], [x1, y1, z0], [x1, y1, z1], [x1, y0, z1]], c);
      this.face([-1, 0, 0], [[x0, y0, z0], [x0, y1, z0], [x0, y1, z1], [x0, y0, z1]], c);
    }
    // An upright cylinder (or an oval one) with a lid.
    cyl(cx, cz, y0, y1, rx, rz, c, seg = 16) {
      const ring = [];
      for (let s = 0; s <= seg; s++) {
        const a = s / seg * Math.PI * 2, co = Math.cos(a), si = Math.sin(a);
        ring.push([this.vert(cx + co * rx, y0, cz + si * rz, co, 0, si, c), this.vert(cx + co * rx, y1, cz + si * rz, co, 0, si, c),
          this.vert(cx + co * rx, y1, cz + si * rz, 0, 1, 0, c)]);
      }
      const mid = this.vert(cx, y1, cz, 0, 1, 0, c);
      for (let s = 0; s < seg; s++) {
        this.quad(ring[s][0], ring[s + 1][0], ring[s + 1][1], ring[s][1]);
        this.i.push(mid, ring[s][2], ring[s + 1][2]);
      }
    }
    sphere(cx, cy, cz, r, c, sy = 1, lat = 8, lon = 14) {
      const base = this.v.length / 9;
      for (let a = 0; a <= lat; a++) {
        const th = a / lat * Math.PI;
        for (let b = 0; b <= lon; b++) {
          const ph = b / lon * Math.PI * 2, nx = Math.sin(th) * Math.cos(ph), ny = Math.cos(th), nz = Math.sin(th) * Math.sin(ph);
          this.vert(cx + r * nx, cy + r * ny * sy, cz + r * nz, nx, ny, nz, c);
        }
      }
      for (let a = 0; a < lat; a++) for (let b = 0; b < lon; b++) {
        const i = base + a * (lon + 1) + b;
        this.quad(i, i + lon + 1, i + lon + 2, i + 1);
      }
    }
  }

  // Matrices, column-major as WebGL wants them.
  const sub = (a, b) => [a[0] - b[0], a[1] - b[1], a[2] - b[2]];
  const cross = (a, b) => [a[1] * b[2] - a[2] * b[1], a[2] * b[0] - a[0] * b[2], a[0] * b[1] - a[1] * b[0]];
  const dot = (a, b) => a[0] * b[0] + a[1] * b[1] + a[2] * b[2];
  const norm = a => { const l = Math.hypot(...a) || 1; return a.map(v => v / l); };
  function perspective(fy, asp, n, f) {
    const t = 1 / Math.tan(fy / 2), nf = 1 / (n - f);
    return [t / asp, 0, 0, 0, 0, t, 0, 0, 0, 0, (f + n) * nf, -1, 0, 0, 2 * f * n * nf, 0];
  }
  function lookAt(e, c) {
    const z = norm(sub(e, c)), x = norm(cross([0, 1, 0], z)), y = cross(z, x);
    return [x[0], y[0], z[0], 0, x[1], y[1], z[1], 0, x[2], y[2], z[2], 0, -dot(x, e), -dot(y, e), -dot(z, e), 1];
  }
  function mul(a, b) {
    const o = new Array(16);
    for (let c = 0; c < 4; c++) for (let r = 0; r < 4; r++) {
      o[c * 4 + r] = a[r] * b[c * 4] + a[4 + r] * b[c * 4 + 1] + a[8 + r] * b[c * 4 + 2] + a[12 + r] * b[c * 4 + 3];
    }
    return o;
  }
  // A model at (x, y, z) turned by angle a about the vertical (0 faces +z)
  // and scaled by k.
  const model = (x, y, z, a, k = 1) => { const c = Math.cos(a) * k, s = Math.sin(a) * k; return [c, 0, -s, 0, 0, k, 0, 0, s, 0, c, 0, x, y, z, 1]; };
  const SIZE = 1.45; // people are drawn a little larger than the furniture, to read at a glance
  const IDENTITY = model(0, 0, 0, 0);

  const VS = `attribute vec3 aP; attribute vec3 aN; attribute vec3 aC;
uniform mat4 uVP; uniform mat4 uM; varying vec3 vC;
void main() {
  vec3 n = normalize((uM * vec4(aN, 0.0)).xyz);
  float d = max(dot(n, normalize(vec3(-0.35, 1.0, 0.55))), 0.0);
  vC = aC * (0.5 + 0.18 * n.y + 0.4 * d);
  gl_Position = uVP * uM * vec4(aP, 1.0);
}`;
  const FS = `precision mediump float; varying vec3 vC; void main() { gl_FragColor = vec4(min(vC, vec3(1.0)), 1.0); }`;

  // Furniture for each room, and the seats in it: [x, z, facing, standing].
  // Facing 0 looks to the front (+z), PI to the back.
  const PI = Math.PI;
  function furnish(g, R, C, deskCount) {
    const { x, z, w, d } = R, seats = [], cx = x + w / 2;
    const stool = (sx, sz) => g.cyl(sx, sz, 0, 9, 7, 7, mix(C.tint(R.id), C.ink, 0.35), 10);
    const plant = (px, pz) => { g.cyl(px, pz, 0, 10, 7, 7, C.pot, 10); g.sphere(px, 20, pz, 11, C.leaf, 1.1, 6, 10); };
    const table = (x0, z0, x1, z1, ht) => { g.box(x0, ht - 3, z0, x1, ht, z1, C.table); g.box((x0 + x1) / 2 - 3, 0, (z0 + z1) / 2 - 3, (x0 + x1) / 2 + 3, ht - 3, (z0 + z1) / 2 + 3, C.wood); };
    const sit = (sx, sz, face) => { stool(sx, sz); seats.push([sx, sz, face]); };
    switch (R.id) {
      case "library": {
        for (let i = 0; i < 3; i++) {
          const sx = x + 12 + i * ((w - 24) / 3), sw = (w - 24) / 3 - 6;
          g.box(sx, 0, z + 5, sx + sw, 40, z + 17, C.wood);
          for (const by of [6, 22]) for (let b = 0; b < 6; b++) {
            const bw = (sw - 6) / 6;
            g.box(sx + 3 + b * bw, by, z + 15, sx + 3 + b * bw + bw - 1.5, by + 11 + ((b + i) % 3), z + 18.5, C.books[(b + i + by) % 4]);
          }
        }
        for (const tx of [x + 20, x + w / 2 + 6]) {
          const tw = w / 2 - 26;
          table(tx, z + 95, tx + tw, z + 125, 14);
          g.box(tx + 10, 14, z + 102, tx + 26, 14.6, z + 114, C.white);
          sit(tx + 16, z + 83, 0); sit(tx + tw - 16, z + 83, 0); sit(tx + 16, z + 140, PI); sit(tx + tw - 16, z + 140, PI);
        }
        break;
      }
      case "planning": {
        g.box(x + 16, 4, z + 4, x + w - 16, 54, z + 8, C.white);
        for (let i = 0; i < 12; i++) {
          const nx = x + 26 + (i % 6) * ((w - 52) / 6), ny = 34 - Math.floor(i / 6) * 20;
          g.box(nx, ny, z + 8, nx + 20, ny + 14, z + 9.5, C.notes[(i * 7) % 4]);
        }
        g.cyl(cx, z + 150, 18, 21, 34, 16, C.table); g.cyl(cx, z + 150, 0, 18, 3, 3, C.wood, 8);
        for (const sx of [x + 45, cx, x + w - 45]) sit(sx, z + 60, PI);
        sit(cx - 62, z + 150, PI / 2); sit(cx + 62, z + 150, -PI / 2); sit(cx, z + 190, PI);
        break;
      }
      case "meeting": {
        g.cyl(cx, z + 122, 12, 15, 74, 30, C.table); g.cyl(cx, z + 122, 0, 12, 4, 4, C.wood, 8);
        g.box(x + 22, 14, z + 4, x + 86, 48, z + 7, C.screen);
        plant(x + w - 24, z + 26);
        sit(cx - 38, z + 80, 0); sit(cx + 38, z + 80, 0); sit(cx - 96, z + 122, PI / 2); sit(cx + 96, z + 122, -PI / 2);
        sit(cx - 38, z + 164, PI); sit(cx + 38, z + 164, PI);
        break;
      }
      case "manager": {
        const chair = mix(C.tint(R.id), C.ink, 0.3);
        g.box(cx - 13, 0, z + 18, cx + 13, 30, z + 26, chair);
        g.box(cx - 13, 0, z + 18, cx + 13, 12, z + 40, chair);
        g.box(x + 30, 0, z + 50, x + w - 30, 16, z + 80, C.wood, mix(C.wood, [1, 1, 1], 0.12));
        g.box(cx - 14, 16, z + 56, cx + 14, 32, z + 59, C.screen);
        plant(x + 22, z + d - 26); plant(x + w - 22, z + d - 26);
        sit(cx - 40, z + 110, PI); sit(cx + 40, z + 110, PI); sit(cx - 40, z + 160, PI); sit(cx + 40, z + 160, PI);
        sit(cx, z + 135, PI); sit(x + 46, z + 135, PI / 2);
        break;
      }
      case "workshop": {
        for (const bz of [z + 50, z + 150]) {
          g.box(x + 14, 0, bz, x + w - 56, 14, bz + 24, C.metal);
          for (let m = 0; m < 3; m++) {
            const mx = x + 30 + m * ((w - 86) / 3);
            g.box(mx - 10, 14, bz + 16, mx + 10, 28, bz + 18, C.screen);
            sit(mx, bz - 13, 0);
          }
        }
        g.box(x + w - 44, 0, z + 30, x + w - 14, 52, z + 110, mix(C.metal, C.ink, 0.25));
        for (let l = 0; l < 6; l++) g.box(x + w - 46, 10 + l * 7, z + 40 + (l % 3) * 22, x + w - 44, 12 + l * 7, z + 46 + (l % 3) * 22, C.led);
        break;
      }
      case "desk": {
        const n = Math.max(deskCount, 1), cols = n <= 4 ? 2 : 3, rows = Math.ceil(n / cols);
        const cw = (w - 20) / cols, ch = Math.min(80, (d - 70) / rows);
        for (let i = 0; i < n; i++) {
          const dx = x + 10 + (i % cols) * cw + cw / 2, dz = z + 56 + Math.floor(i / cols) * ch;
          g.box(dx - 24, 0, dz, dx + 24, 14, dz + 18, C.wood, mix(C.wood, [1, 1, 1], 0.12));
          g.box(dx - 9, 14, dz + 2, dx + 9, 25, dz + 4, C.screen);
          sit(dx, dz - 12, 0);
        }
        break;
      }
      case "mail": {
        const cab = cx - 30 - (x + 12);
        g.box(x + 12, 0, z + 5, cx - 30, 46, z + 18, C.wood);
        for (let i = 0; i < 15; i++) {
          const sx = x + 15 + (i % 5) * ((cab - 6) / 5), sy = 6 + Math.floor(i / 5) * 13;
          g.box(sx, sy, z + 17, sx + (cab - 6) / 5 - 2, sy + 10, z + 18.5, i % 4 ? C.slot : C.white);
        }
        g.box(cx + 30, 0, z + 8, x + w - 12, 22, z + 30, C.box);
        table(x + 36, z + 120, x + w - 36, z + 148, 14);
        g.box(x + 52, 14, z + 126, x + 72, 14.6, z + 140, C.white);
        g.box(x + w - 78, 14, z + 124, x + w - 54, 26, z + 142, C.box);
        sit(x + 64, z + 108, 0); sit(x + w - 64, z + 108, 0); sit(cx, z + 108, 0);
        sit(x + 64, z + 162, PI); sit(cx, z + 162, PI); sit(x + w - 64, z + 162, PI);
        break;
      }
      case "lounge": {
        const sofa = mix(C.paper, C.tint(R.id), 0.55), cushion = mix(C.paper, C.tint(R.id), 0.35);
        g.box(x + w - 50, 0, z + 60, x + w - 14, 9, z + 200, sofa);
        g.box(x + w - 26, 0, z + 60, x + w - 14, 26, z + 200, sofa);
        g.box(x + w - 50, 0, z + 52, x + w - 14, 18, z + 60, sofa);
        g.box(x + w - 50, 0, z + 200, x + w - 14, 18, z + 208, sofa);
        for (const sz of [z + 90, z + 130, z + 170]) { g.box(x + w - 48, 9, sz - 18, x + w - 28, 12, sz + 18, cushion); seats.push([x + w - 38, sz, -PI / 2]); }
        g.cyl(cx - 14, z + 130, 10, 12, 26, 18, C.table); g.cyl(cx - 14, z + 130, 0, 10, 3, 3, C.wood, 8);
        g.cyl(cx - 12, z + 130, 12, 17, 3, 3, C.white, 8);
        for (const [px, pz, f] of [[x + 42, z + 110, PI / 2], [x + 42, z + 160, PI / 2], [cx - 40, z + 220, PI], [cx + 10, z + 220, PI]]) {
          g.cyl(px, pz, 0, 9, 11, 11, cushion, 12); seats.push([px, pz, f]);
        }
        g.box(x + 14, 0, z + d - 44, x + 40, 34, z + d - 16, C.metal);
        g.box(x + 18, 22, z + d - 16, x + 36, 30, z + d - 15, C.screen);
        plant(x + 26, z + 40);
        break;
      }
    }
    return seats;
  }

  // A seat for the n-th person in a room: the room's own seats first, then
  // standing spots over the room's floor for a crowd.
  function seatFor(R, n) {
    if (n < R.seats.length) return R.seats[n];
    const k = n - R.seats.length, cols = 5;
    return [R.x + 24 + (k % cols) * ((R.w - 48) / (cols - 1)), R.z + R.d - 24 - Math.floor(k / cols) * 30, 0, true];
  }
  function roomAt(px, pz) {
    for (const R of Object.values(ROOMS)) if (px >= R.x && px <= R.x + R.w && pz >= R.z && pz <= R.z + R.d) return R;
    return null;
  }
  // Doors face the corridor, in the middle of each room's wall.
  const exitVia = (R, lane) => R.top ? [[R.cx, R.z + R.d - 14], [R.cx, lane]] : [[R.cx, R.z + 14], [R.cx, lane]];
  function path(from, to, R, lane) {
    const here = roomAt(from[0], from[1]);
    if (here && here.id === R.id) return [to];
    const pts = [];
    if (here) pts.push(...exitVia(here, lane));
    else pts.push([from[0], lane]);
    pts.push(...exitVia(R, lane).reverse(), to);
    return pts;
  }

  // The building: floor, corridor, rooms with walls and doors, furniture.
  function building(C, deskCount) {
    const g = new Geo();
    g.box(0, -8, 0, VW, 0, VD, C.base);
    g.box(M, 0, HALL.z, VW - M, 0.4, HALL.z + HALL.d, C.hall);
    g.box(M + 30, 0.4, HALL.z + HALL.d / 2 - 9, VW - M - 30, 0.8, HALL.z + HALL.d / 2 + 9, C.runner);
    for (const R of Object.values(ROOMS)) {
      const { x, z, w, d } = R, t = 3, door = 26;
      g.box(x, 0, z, x + w, 0.6, z + d, C.floor(R.id));
      const wall = (x0, z0, x1, z1) => g.box(x0, 0, z0, x1, WALL, z1, C.wall, C.wallTop);
      wall(x, z, x + t, z + d); wall(x + w - t, z, x + w, z + d);
      const doorZ = R.top ? z + d - t : z, backZ = R.top ? z : z + d - t;
      wall(x, backZ, x + w, backZ + t);
      wall(x, doorZ, R.cx - door, doorZ + t); wall(R.cx + door, doorZ, x + w, doorZ + t);
      R.seats = furnish(g, R, C, deskCount);
    }
    return g;
  }

  // A person, built at the origin facing +z: body, arms, head, eyes and
  // hair. Legs are separate so they can walk.
  function personGeo(look) {
    const g = new Geo(), col = hex(look.colour), skin = hex(look.skin), hair = hex(look.hair);
    g.cyl(0, 0, 12, 29, 8, 6.5, col, 14);
    g.cyl(0, 0, 20, 22, 8.3, 6.8, mix(col, [0, 0, 0], 0.2), 14);
    g.box(-11.5, 15, -2, -8.2, 27, 2, mix(col, [0, 0, 0], 0.12));
    g.box(8.2, 15, -2, 11.5, 27, 2, mix(col, [0, 0, 0], 0.12));
    g.sphere(0, 37, 0, 7.5, skin);
    g.box(-3.4, 37, 6.4, -1.6, 39.2, 7.6, [0.1, 0.1, 0.12]);
    g.box(1.6, 37, 6.4, 3.4, 39.2, 7.6, [0.1, 0.1, 0.12]);
    g.sphere(0, 39.5, -1.5, 7.8, hair, 0.8);
    if (look.style === 1) g.box(-6.5, 29, -7.5, 6.5, 39, -3, hair);
    if (look.style === 2) g.sphere(0, 46.5, -2.5, 3.6, hair);
    return g;
  }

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

    // People and drawing state.
    const SPEED = 170, DWELL = 2500, WORK_BEAT = 450;
    const people = {}, meshes = new Map(); // agent name -> its state, its body mesh
    let roster = [], rooms = [], built = "", pinned = "", C = null;
    let raf = 0, last = 0, beat = 0;
    let prog = null, loc = {}, scene = null, legL = null, legR = null, shadow = null;

    const status = h("span", { class: "badge" }, "Connecting");
    const reset = h("button", { type: "button", class: "btn small" }, "Reset view");
    const canvas = h("canvas", { class: "office3d", tabindex: 0, role: "img", "aria-label": "The office floor in 3D. The list below says who is where." });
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
      const vb = gl.createBuffer(), ib = gl.createBuffer();
      gl.bindBuffer(gl.ARRAY_BUFFER, vb);
      gl.bufferData(gl.ARRAY_BUFFER, new Float32Array(geo.v), gl.STATIC_DRAW);
      gl.bindBuffer(gl.ELEMENT_ARRAY_BUFFER, ib);
      gl.bufferData(gl.ELEMENT_ARRAY_BUFFER, new Uint16Array(geo.i), gl.STATIC_DRAW);
      return { vb, ib, n: geo.i.length };
    }
    function free(mesh) { if (mesh && prog) { gl.deleteBuffer(mesh.vb); gl.deleteBuffer(mesh.ib); } }
    function drawMesh(mesh, m) {
      gl.bindBuffer(gl.ARRAY_BUFFER, mesh.vb);
      gl.vertexAttribPointer(loc.aP, 3, gl.FLOAT, false, 36, 0);
      gl.vertexAttribPointer(loc.aN, 3, gl.FLOAT, false, 36, 12);
      gl.vertexAttribPointer(loc.aC, 3, gl.FLOAT, false, 36, 24);
      gl.bindBuffer(gl.ELEMENT_ARRAY_BUFFER, mesh.ib);
      gl.uniformMatrix4fv(loc.uM, false, m);
      gl.drawElements(gl.TRIANGLES, mesh.n, gl.UNSIGNED_SHORT, 0);
    }
    function setup() {
      const sh = (type, src) => { const s = gl.createShader(type); gl.shaderSource(s, src); gl.compileShader(s); return s; };
      prog = gl.createProgram();
      gl.attachShader(prog, sh(gl.VERTEX_SHADER, VS));
      gl.attachShader(prog, sh(gl.FRAGMENT_SHADER, FS));
      gl.linkProgram(prog);
      gl.useProgram(prog);
      loc = {};
      for (const a of ["aP", "aN", "aC"]) { loc[a] = gl.getAttribLocation(prog, a); gl.enableVertexAttribArray(loc[a]); }
      for (const u of ["uVP", "uM"]) loc[u] = gl.getUniformLocation(prog, u);
      gl.enable(gl.DEPTH_TEST);
      built = "";
      scene = legL = legR = shadow = null;
      meshes.clear();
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

    // The camera orbits the middle of the floor.
    // On a narrow screen it starts turned a quarter, so the long side of
    // the floor runs down the screen.
    const cam = { yaw: 0, pitch: 1.0, dist: 0, fit: 1000, home: 0 };
    let W = 1, H = 1, vp = IDENTITY;
    function resize() {
      const dpr = Math.min(window.devicePixelRatio || 1, 2);
      W = floor.clientWidth || 1;
      const narrow = W < 640;
      H = Math.round(Math.min(Math.max(W * (narrow ? 1.25 : 0.56), 340), window.innerHeight * 0.72));
      canvas.style.height = H + "px";
      canvas.width = Math.round(W * dpr);
      canvas.height = Math.round(H * dpr);
      // Far enough back that the whole floor fits across and down.
      const home = narrow ? PI / 2 : 0;
      if (home !== cam.home) { cam.yaw += home - cam.home; cam.home = home; }
      const tan = Math.tan(0.35), across = narrow ? 360 : 600, down = narrow ? 470 : 300;
      const fit = Math.max(across / (tan * W / H), down / tan);
      cam.dist = cam.dist ? cam.dist * fit / cam.fit : fit;
      cam.fit = fit;
      invalidate();
    }
    function camera() {
      const t = [VW / 2 + Math.sin(cam.home) * 45, 0, VD / 2 + Math.cos(cam.home) * 45], c = Math.cos(cam.pitch);
      const eye = [t[0] + Math.sin(cam.yaw) * c * cam.dist, Math.sin(cam.pitch) * cam.dist, t[2] + Math.cos(cam.yaw) * c * cam.dist];
      vp = mul(perspective(0.7, W / H, 10, 6000), lookAt(eye, t));
    }
    function project(x, y, z) {
      const cx = vp[0] * x + vp[4] * y + vp[8] * z + vp[12], cy = vp[1] * x + vp[5] * y + vp[9] * z + vp[13];
      const cw = vp[3] * x + vp[7] * y + vp[11] * z + vp[15];
      return cw <= 0 ? null : [(cx / cw + 1) / 2 * W, (1 - cy / cw) / 2 * H];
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
        cam.yaw -= dx * 0.008;
        cam.pitch = Math.min(1.45, Math.max(0.3, cam.pitch + dy * 0.006));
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
    function zoom(f) { cam.dist = Math.min(cam.fit * 1.8, Math.max(cam.fit * 0.3, cam.dist * f)); invalidate(); }
    reset.addEventListener("click", () => { cam.yaw = cam.home; cam.pitch = 1.0; cam.dist = cam.fit; invalidate(); });

    // The building and everyone's meshes, for this team and theme.
    function rebuild() {
      if (!gl || !prog) return;
      const names = roster.map(a => a.name);
      free(scene); free(legL); free(legR); free(shadow);
      for (const m of meshes.values()) free(m);
      meshes.clear();
      C = palette();
      scene = upload(building(C, names.length));
      const leg = sx => { const g = new Geo(); g.box(sx - 2, 0, -2, sx + 2, 12.5, 2, C.legs); return upload(g); };
      legL = leg(-3.4); legR = leg(3.4);
      const sg = new Geo(); sg.cyl(0, 0, 0.7, 0.9, 11, 9, C.shadow, 14); shadow = upload(sg);
      const look = looks(names);
      for (const n of names) meshes.set(n, upload(personGeo(look[n])));
      built = names.join("\n");
      for (const el of labels.querySelectorAll(".o-room")) el.remove();
      for (const R of Object.values(ROOMS)) {
        R.sign = h("div", { class: "o-room" }, NAMES[R.id]);
        R.signW = 0;
        R.sign.style.setProperty("--tint", TINT[R.id]);
        labels.append(R.sign);
      }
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
        const tag = h("div", { class: "o-name" }, a.name);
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
        return;
      }
      if (key === p.wantKey) return; // already there, on the way, or about to go
      p.wantKey = key;
      clearTimeout(p.timer);
      const here = p.room + ":" + p.seat[0] + "," + p.seat[1];
      if (key === here && !p.pts.length) return; // a planned move was called off
      const go = () => {
        p.timer = 0;
        const lane = HALL.z + HALL.d / 2 + ((p.idx % 3) - 1) * 16;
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

    // Drawing. Frames run while someone walks, turns or the camera moves;
    // while people sit and work, a frame every WORK_BEAT for their typing.
    function invalidate() { if (!raf && gl && !document.hidden) raf = requestAnimationFrame(frame); }
    function frame(t) {
      raf = 0;
      if (!prog || !scene) return;
      // After a pause (a background tab), people are already where they
      // were going: nobody walks for a minute to catch up.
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
        if (Math.abs(da) > 0.01) { p.ang += dt === Infinity ? da : da * Math.min(1, dt * 10); busy = true; } else p.ang = want;
        if (p.pts.length) busy = true;
        if (!p.pts.length && p.info && p.info.room !== "lounge") anyWork = true;
      }
      gl.viewport(0, 0, canvas.width, canvas.height);
      gl.clearColor(0, 0, 0, 0);
      gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
      camera();
      gl.uniformMatrix4fv(loc.uVP, false, vp);
      drawMesh(scene, IDENTITY);
      const tick = Math.floor(t / WORK_BEAT);
      for (const [name, p] of Object.entries(people)) {
        const mesh = meshes.get(name);
        if (!mesh) continue;
        const walking = p.pts.length > 0, standing = walking || p.seat[3], working = !walking && p.info && p.info.room !== "lounge";
        const [x, z] = p.pos, phase = p.step / 12 * PI, k = W < 640 ? SIZE * 1.3 : SIZE;
        let y = standing ? 0 : 9 - 12 * k; // seated: on the stool, legs tucked under
        if (walking) y += Math.abs(Math.sin(phase)) * 2;
        else if (working && (tick + p.idx) % 2) y += 1.2;
        drawMesh(shadow, model(x, 0, z, 0, k));
        if (standing) {
          const sw = walking ? Math.sin(phase) * 3.5 * k : 0, s = Math.sin(p.ang), c = Math.cos(p.ang);
          drawMesh(legL, model(x + s * sw, Math.max(0, sw) * 0.4, z + c * sw, p.ang, k));
          drawMesh(legR, model(x - s * sw, Math.max(0, -sw) * 0.4, z - c * sw, p.ang, k));
        }
        drawMesh(mesh, model(x, y, z, p.ang, k));
        // The name under the feet, and a bubble over a working head.
        const foot = project(x, 0, z + 12 * k), head = project(x, y + 52 * k, z);
        p.screen = project(x, y + 26 * k, z);
        p.tag.hidden = !foot;
        if (foot) p.tag.style.transform = `translate(${foot[0].toFixed(1)}px, ${foot[1].toFixed(1)}px) translate(-50%, 0)`;
        p.bubble.hidden = !working || !head;
        if (working && head) p.bubble.style.transform = `translate(${head[0].toFixed(1)}px, ${head[1].toFixed(1)}px) translate(-50%, -100%)`;
      }
      for (const R of Object.values(ROOMS)) {
        if (!R.sign) continue;
        const at = project(R.x + 8, WALL + 2, R.z + 6);
        R.sign.hidden = !at;
        if (at) {
          const sw = R.signW ||= R.sign.offsetWidth; // signs stay inside the canvas
          R.sign.style.transform = `translate(${Math.max(4, Math.min(W - sw - 4, at[0])).toFixed(1)}px, ${Math.max(22, at[1]).toFixed(1)}px) translate(0, -100%)`;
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
    // The theme changes the colours of the building.
    const themed = new MutationObserver(() => rebuild());
    themed.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    const scheme = window.matchMedia("(prefers-color-scheme: dark)");
    scheme.addEventListener("change", rebuild);
    stops.push(() => { themed.disconnect(); scheme.removeEventListener("change", rebuild); });
    if (gl) {
      const ro = new ResizeObserver(resize);
      ro.observe(floor);
      stops.push(() => ro.disconnect());
    }

    // Hover, tap and the one line.
    function nearest(e) {
      const b = canvas.getBoundingClientRect(), mx = e.clientX - b.left, my = e.clientY - b.top;
      let best = "", bd = 30;
      for (const [n, p] of Object.entries(people)) {
        if (!p.screen) continue;
        const d = Math.hypot(p.screen[0] - mx, (p.screen[1] - my) * 0.8);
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
      tip.append(h("strong", {}, cap(name)), h("span", { class: "muted small" }, " " + where(p.info.room)), h("div", {}, line(p.info)));
      tip.hidden = false;
      const at = p.screen || [W / 2, H / 2];
      tip.style.left = Math.max(8, Math.min(W - tip.offsetWidth - 8, at[0] - tip.offsetWidth / 2)) + "px";
      tip.style.top = Math.max(4, at[1] - tip.offsetHeight - 36) + "px";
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
          sw, h("div", { class: "what" }, h("div", {}, h("strong", {}, cap(a.name)), " ", h("span", { class: "muted small" }, NAMES[a.room] || a.room)),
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
