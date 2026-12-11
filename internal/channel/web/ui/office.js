"use strict";
// The office: the team as people on an office floor. Each agent walks to
// the room that fits what it is doing (the server decides the room, from
// the table in office.go), sits down and works there. Hover or tap a person
// for one line about what it is doing.
//
// Light enough for a tab that stays open all day: one event stream, a
// requestAnimationFrame loop that runs only while someone is walking, and
// CSS animations that step a few times a second.
(() => {
  if (typeof pages === "undefined") return;

  const NS = "http://www.w3.org/2000/svg";
  const el = (tag, attrs, ...kids) => {
    const e = document.createElementNS(NS, tag);
    for (const [k, v] of Object.entries(attrs || {})) if (v != null) e.setAttribute(k, v);
    for (const kid of kids.flat()) if (kid != null) e.append(kid instanceof Node ? kid : String(kid));
    return e;
  };

  // The floor: four rooms above a corridor and four below.
  const VW = 1000, VH = 620, M = 20, GAP = 10;
  const RW = (VW - 2 * M - 3 * GAP) / 4;
  const TOP = { y: 20, h: 230 }, BOTTOM = { y: 330, h: 270 };
  const HALL = { y: 250, h: 80 };
  const LAYOUT = [
    ["library", 0, TOP], ["planning", 1, TOP], ["meeting", 2, TOP], ["manager", 3, TOP],
    ["workshop", 0, BOTTOM], ["desk", 1, BOTTOM], ["mail", 2, BOTTOM], ["lounge", 3, BOTTOM],
  ];
  const ROOMS = {};
  for (const [id, col, row] of LAYOUT) {
    const x = M + col * (RW + GAP);
    ROOMS[id] = { id, x, y: row.y, w: RW, h: row.h, top: row === TOP, cx: x + RW / 2 };
  }
  const NAMES = { library: "Library", planning: "Planning room", meeting: "Meeting room", manager: "Manager's office",
    workshop: "Workshop", desk: "Desks", mail: "Mail room", lounge: "Lounge" };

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

  // Furniture, drawn once per page. Seats are where a person's feet go.
  const rect = (x, y, w, h, cls, rx) => el("rect", { x, y, width: w, height: h, rx: rx ?? 3, class: cls });
  const circ = (cx, cy, r, cls) => el("circle", { cx, cy, r, class: cls });
  function furnish(R, deskCount) {
    const g = el("g", {}), seats = [];
    const { x, y, w, h } = R;
    switch (R.id) {
      case "library": {
        for (let i = 0; i < 3; i++) {
          const sx = x + 14 + i * ((w - 28) / 3), sw = (w - 28) / 3 - 6;
          g.append(rect(sx, y + 30, sw, 22, "f-wood", 2));
          for (let b = 0; b < 7; b++) g.append(rect(sx + 4 + b * (sw - 8) / 7, y + 33, (sw - 8) / 7 - 2, 16, "book b" + ((b + i) % 4), 1));
        }
        for (const tx of [x + 22, x + w / 2 + 8]) {
          g.append(rect(tx, y + 112, w / 2 - 30, 30, "f-table", 4));
          g.append(rect(tx + 10, y + 120, 16, 12, "f-paper", 1));
          seats.push([tx + 18, y + 108], [tx + w / 2 - 48, y + 108], [tx + 18, y + 176], [tx + w / 2 - 48, y + 176]);
        }
        break;
      }
      case "planning": {
        g.append(rect(x + 16, y + 30, w - 32, 54, "f-board", 4));
        const notes = ["n0", "n1", "n2", "n3"];
        for (let i = 0; i < 12; i++) g.append(rect(x + 26 + (i % 6) * ((w - 52) / 6), y + 38 + Math.floor(i / 6) * 22, 22, 16, "note " + notes[(i * 7) % 4], 2));
        g.append(rect(x + w / 2 - 34, y + 138, 68, 24, "f-table", 12));
        seats.push([x + 50, y + 130], [x + w - 50, y + 130], [x + w / 2 - 50, y + 196], [x + w / 2 + 50, y + 196], [x + 40, y + 196], [x + w - 40, y + 196]);
        break;
      }
      case "meeting": {
        const cx = x + w / 2;
        g.append(el("ellipse", { cx, cy: y + 128, rx: 78, ry: 34, class: "f-table" }));
        g.append(rect(x + 20, y + 30, 46, 30, "f-screen", 3));
        g.append(circ(x + w - 28, y + 44, 13, "f-plant"));
        seats.push([cx - 40, y + 98], [cx + 40, y + 98], [cx - 96, y + 140], [cx + 96, y + 140], [cx - 40, y + 186], [cx + 40, y + 186]);
        break;
      }
      case "manager": {
        g.append(rect(x + 30, y + 52, w - 60, 34, "f-wood", 5));
        g.append(rect(x + w / 2 - 14, y + 30, 28, 20, "f-chair", 8));
        g.append(rect(x + 44, y + 58, 26, 18, "f-screen", 2));
        g.append(circ(x + 22, y + 200, 14, "f-plant"));
        g.append(circ(x + w - 22, y + 200, 14, "f-plant"));
        seats.push([x + w / 2 - 44, y + 140], [x + w / 2 + 44, y + 140], [x + w / 2 - 44, y + 196], [x + w / 2 + 44, y + 196], [x + w / 2, y + 168], [x + 50, y + 168]);
        break;
      }
      case "workshop": {
        for (const [bx, by] of [[x + 16, y + 36], [x + 16, y + 140]]) {
          g.append(rect(bx, by, w - 70, 26, "f-bench", 3));
          for (let m = 0; m < 3; m++) g.append(rect(bx + 10 + m * ((w - 90) / 3), by + 4, 26, 16, "f-screen", 2));
          for (let m = 0; m < 3; m++) seats.push([bx + 23 + m * ((w - 90) / 3), by + 72]);
        }
        g.append(rect(x + w - 44, y + 30, 30, 70, "f-rack", 3));
        for (let l = 0; l < 6; l++) g.append(circ(x + w - 36, y + 40 + l * 10, 2, "led"));
        break;
      }
      case "desk": {
        const cols = deskCount <= 4 ? 2 : 3, rows = Math.max(1, Math.ceil(deskCount / cols));
        const cw = (w - 20) / cols, ch = Math.min(84, (h - 30) / rows);
        for (let i = 0; i < Math.max(deskCount, 1); i++) {
          const dx = x + 10 + (i % cols) * cw + cw / 2, dy = y + 28 + Math.floor(i / cols) * ch;
          g.append(rect(dx - 26, dy, 52, 18, "f-wood", 3), rect(dx - 9, dy + 2, 18, 12, "f-screen", 2));
          seats.push([dx, dy + 52]);
        }
        break;
      }
      case "mail": {
        g.append(rect(x + 16, y + 30, w - 32, 48, "f-wood", 3));
        for (let i = 0; i < 24; i++) g.append(rect(x + 20 + (i % 8) * ((w - 40) / 8), y + 33 + Math.floor(i / 8) * 15, (w - 40) / 8 - 3, 12, i % 5 ? "f-slot" : "f-slot full", 1));
        g.append(rect(x + 36, y + 130, w - 72, 26, "f-table", 4));
        g.append(rect(x + 50, y + 136, 22, 14, "f-paper", 1), rect(x + w - 80, y + 134, 26, 18, "f-box", 2));
        seats.push([x + 60, y + 124], [x + w - 60, y + 124], [x + 60, y + 200], [x + w / 2, y + 200], [x + w - 60, y + 200], [x + w / 2, y + 124]);
        break;
      }
      case "lounge": {
        g.append(rect(x + 20, y + 34, w - 40, 34, "f-sofa", 10));
        for (let c = 0; c < 3; c++) g.append(rect(x + 26 + c * ((w - 52) / 3), y + 40, (w - 52) / 3 - 4, 20, "f-cushion", 6));
        g.append(el("ellipse", { cx: x + w / 2, cy: y + 120, rx: 34, ry: 16, class: "f-table" }));
        g.append(rect(x + w - 44, y + 178, 26, 36, "f-rack", 4), circ(x + w - 31, y + 190, 4, "f-cup"));
        g.append(circ(x + 26, y + 220, 14, "f-plant"));
        seats.push([x + 50, y + 82], [x + w / 2, y + 82], [x + w - 50, y + 82], [x + 46, y + 160], [x + w / 2 + 10, y + 176], [x + w - 70, y + 230], [x + 80, y + 236]);
        break;
      }
    }
    return { g, seats };
  }

  // A seat for the n-th person in a room: the room's own seats first, then
  // a grid over the room's floor for a crowd.
  function seatFor(R, n) {
    if (n < R.seats.length) return R.seats[n];
    const k = n - R.seats.length, cols = 5;
    return [R.x + 24 + (k % cols) * ((R.w - 48) / (cols - 1)), R.y + R.h - 24 - Math.floor(k / cols) * 30];
  }
  function roomAt(px, py) {
    for (const R of Object.values(ROOMS)) if (px >= R.x && px <= R.x + R.w && py >= R.y && py <= R.y + R.h) return R;
    return null;
  }
  // Doors face the corridor, in the middle of each room's wall.
  function exitVia(R, lane) {
    return R.top ? [[R.cx, R.y + R.h - 14], [R.cx, lane]] : [[R.cx, R.y + 14], [R.cx, lane]];
  }
  function path(from, to, R, lane) {
    const here = roomAt(from[0], from[1]);
    if (here && here.id === R.id) return [to];
    const pts = [];
    if (here) pts.push(...exitVia(here, lane));
    else pts.push([from[0], lane]);
    pts.push(...exitVia(R, lane).reverse(), to);
    return pts;
  }

  // A person: shadow, legs, body, head and hair, a bubble when working and
  // a name tag. Drawn at the origin; the group moves.
  const BUBBLE = {
    library: ["M-3 -1a3 3 0 1 0 6 0a3 3 0 1 0-6 0", "M2 2l3 3"],
    workshop: ["M-4 3l5-5", "M1 -2a2.5 2.5 0 1 0 3-3", "M-5 4l1 1"],
    planning: ["M-4 -4h8v8h-8z", "M-2 -1h4", "M-2 1.5h3"],
    meeting: ["M-5 -3h6v4h-4l-2 2z", "M2 -1h3v4l-2-1h-1"],
    manager: ["M-2 -3a2 2 0 1 1 3 2c-1 .6-1 1-1 2", "M0 4v.5"],
    mail: ["M-5 -3h10v7h-10z", "M-5 -3l5 4l5-4"],
    desk: ["M-4 1h.5", "M0 1h.5", "M4 1h.5"],
  };
  function person(name, look) {
    const legs = el("g", { class: "legs" }, rect(-6, -9, 4.5, 9, "leg", 2), rect(1.5, -9, 4.5, 9, "leg", 2));
    const hair = look.style === 0 ? el("path", { d: "M-8 -34a8 8 0 0 1 16 0v-1h-16z", fill: look.hair })
      : look.style === 1 ? el("path", { d: "M-8.5 -32a8.5 8.5 0 0 1 17 0c-3-3-9-4-17 0z", fill: look.hair })
        : el("g", {}, el("path", { d: "M-8 -33a8 8 0 0 1 16 0z", fill: look.hair }), el("circle", { cx: 0, cy: -43, r: 3.6, fill: look.hair }));
    const body = el("g", { class: "bodyg" },
      el("rect", { x: -9.5, y: -27, width: 19, height: 19, rx: 7, fill: look.colour }),
      el("rect", { x: -9.5, y: -15, width: 19, height: 4, fill: "rgba(0,0,0,.12)" }),
      el("circle", { cx: 0, cy: -34, r: 7.6, fill: look.skin }), hair);
    const glyph = el("g", { class: "glyph" });
    const bubble = el("g", { class: "bubble", transform: "translate(13 -48)" }, el("rect", { x: -9, y: -8, width: 18, height: 16, rx: 6, class: "bubble-bg" }), glyph);
    const tag = el("text", { y: 16, class: "tag" }, name);
    const g = el("g", { class: "person", tabindex: 0, role: "button" },
      el("ellipse", { cx: 0, cy: 0, rx: 11, ry: 3.6, class: "shadow" }), legs, body, bubble, tag);
    return { g, legs, body, bubble, glyph };
  }

  pages.office = view => {
    view.className = "office-page";
    const abort = new AbortController();
    onLeave(() => abort.abort());

    const status = h("span", { class: "badge" }, "Connecting");
    const svg = el("svg", { viewBox: `0 0 ${VW} ${VH}`, class: "office", role: "img", "aria-label": "The office floor" });
    const tip = h("div", { class: "office-tip", hidden: true });
    const floor = h("div", { class: "office-floor" }, svg, tip);
    const who = h("div", { class: "lines" });
    const key = h("div", { class: "office-key" });
    view.append(
      h("div", { class: "panel" },
        h("div", { class: "cardhead" }, h("h3", {}, "Your team at work"), status),
        h("p", { class: "small muted" }, "Each person walks to the room that fits what they are doing. Hover or tap someone to see what they are on."),
        floor),
      h("div", { class: "office-below" },
        h("div", { class: "panel" }, h("h3", {}, "Who is where"), who),
        h("details", { class: "panel" }, h("summary", {}, "What the rooms mean"), key)));

    // The building.
    const furnitureLayer = el("g", {}), peopleLayer = el("g", {});
    svg.append(rect(6, 6, VW - 12, VH - 12, "o-outer", 18), rect(M, HALL.y, VW - 2 * M, HALL.h, "o-hall", 0),
      rect(M + 30, HALL.y + HALL.h / 2 - 9, VW - 2 * M - 60, 18, "o-runner", 9), furnitureLayer, peopleLayer);

    let roster = [], people = {}, team = {}, rooms = [];
    let built = "";
    function build(names) {
      const sig = names.join("\n");
      if (sig === built) return;
      built = sig;
      furnitureLayer.textContent = "";
      for (const R of Object.values(ROOMS)) {
        const { g, seats } = furnish(R, names.length);
        R.seats = seats;
        const doorY = R.top ? R.y + R.h - 4 : R.y - 4;
        furnitureLayer.append(el("g", { class: "room r-" + R.id },
          rect(R.x, R.y, R.w, R.h, "o-room", 10), g,
          rect(R.cx - 24, doorY, 48, 8, "o-door", 2),
          el("g", { transform: `translate(${R.x + 10} ${R.y + 8})` },
            rect(0, 0, NAMES[R.id].length * 6.6 + 14, 18, "o-label-bg", 9), el("text", { x: 7, y: 13, class: "o-label" }, NAMES[R.id]))));
      }
      team = looks(names);
      for (const n of Object.keys(people)) if (!names.includes(n)) { people[n].p.g.remove(); delete people[n]; }
    }

    // Placing people. Each agent has a target seat; walkers follow a path
    // of points at a steady pace; someone who just sat down stays a moment
    // before the next move, so quick tool calls don't make them sprint.
    const SPEED = 190, DWELL = 2500;
    let raf = 0, last = 0, pinned = "";
    function place(a, idx, n, first) {
      const R = ROOMS[a.room] || ROOMS.desk;
      const seat = R.id === "desk" ? R.seats[idx] || seatFor(R, idx) : seatFor(R, n);
      let p = people[a.name];
      if (!p) {
        const look = team[a.name] || looks([a.name])[a.name];
        const parts = person(a.name, look);
        p = people[a.name] = { p: parts, pos: seat.slice(), pts: [], room: R.id, seat, arrived: 0, timer: 0, wantKey: "", idx, step: 0 };
        parts.g.addEventListener("pointerenter", () => showTip(a.name));
        parts.g.addEventListener("pointerleave", () => { if (pinned !== a.name) hideTip(); });
        parts.g.addEventListener("focus", () => showTip(a.name));
        parts.g.addEventListener("blur", () => { if (pinned !== a.name) hideTip(); });
        parts.g.addEventListener("click", e => { e.stopPropagation(); pin(a.name); });
        peopleLayer.append(parts.g);
        first = true;
      }
      p.info = a;
      p.idx = idx;
      p.want = R.id;
      p.wantN = n;
      const key = R.id + ":" + seat.join(",");
      if (first) {
        Object.assign(p, { pos: seat.slice(), seat, room: R.id, pts: [], arrived: performance.now() - DWELL, wantKey: key });
        clearTimeout(p.timer);
        draw(p);
        setPose(p);
        return;
      }
      setPose(p);
      if (key === p.wantKey) return; // already there, on the way, or about to go
      p.wantKey = key;
      clearTimeout(p.timer);
      const here = p.room + ":" + p.seat.join(",");
      if (key === here && !p.pts.length) return; // a planned move was called off
      const go = () => {
        p.timer = 0;
        const lane = HALL.y + HALL.h / 2 + ((p.idx % 3) - 1) * 18;
        p.pts = path(p.pos, seat, R, lane);
        p.room = R.id;
        p.seat = seat;
        setPose(p);
        kick();
      };
      const wait = DWELL - (performance.now() - p.arrived);
      if (!p.pts.length && wait > 0) p.timer = setTimeout(go, wait);
      else go();
    }
    function setPose(p) {
      const walking = p.pts.length > 0, working = !walking && p.info && p.info.room !== "lounge";
      p.p.g.classList.toggle("walking", walking);
      p.p.g.classList.toggle("seated", !walking);
      p.p.g.classList.toggle("working", working);
      const glyph = BUBBLE[p.info?.room] || BUBBLE.desk;
      if (p.p.glyph.dataset.room !== p.info?.room) {
        p.p.glyph.dataset.room = p.info?.room || "";
        p.p.glyph.textContent = "";
        for (const d of glyph) p.p.glyph.append(el("path", { d }));
      }
      p.p.g.setAttribute("aria-label", `${p.info?.name}: ${line(p.info)}`);
    }
    function draw(p) {
      p.p.g.setAttribute("transform", `translate(${p.pos[0].toFixed(1)} ${p.pos[1].toFixed(1)})`);
    }
    function kick() { if (!raf && !document.hidden) { last = performance.now(); raf = requestAnimationFrame(frame); } }
    function frame(t) {
      raf = 0;
      // After a pause (a background tab), people are already where they
      // were going: nobody walks for a minute to catch up.
      const gap = (t - last) / 1000, dt = gap > 2 ? Infinity : Math.min(0.1, gap);
      last = t;
      let moving = false;
      for (const p of Object.values(people)) {
        if (!p.pts.length) continue;
        let budget = SPEED * dt;
        while (budget > 0 && p.pts.length) {
          const [tx, ty] = p.pts[0], dx = tx - p.pos[0], dy = ty - p.pos[1], d = Math.hypot(dx, dy);
          if (d <= budget) { p.pos = [tx, ty]; p.pts.shift(); budget -= d; p.step += d; } else { p.pos = [p.pos[0] + dx / d * budget, p.pos[1] + dy / d * budget]; p.step += budget; budget = 0; }
        }
        // Legs swap every few steps: a two-frame walk.
        p.p.legs.classList.toggle("alt", Math.floor(p.step / 9) % 2 === 1);
        draw(p);
        if (p.pts.length) moving = true;
        else { p.arrived = performance.now(); setPose(p); }
      }
      // Whoever is lower on the floor is drawn in front.
      const order = Object.values(people).sort((a, b) => a.pos[1] - b.pos[1]);
      if (order.some((p, i) => peopleLayer.children[i] !== p.p.g)) for (const p of order) peopleLayer.append(p.p.g);
      if (moving) raf = requestAnimationFrame(frame);
      if (pinned) showTip(pinned);
    }
    const onVisible = () => { if (!document.hidden) { for (const p of Object.values(people)) if (p.pts.length) { kick(); break; } } };
    document.addEventListener("visibilitychange", onVisible);
    onLeave(() => { document.removeEventListener("visibilitychange", onVisible); cancelAnimationFrame(raf); for (const p of Object.values(people)) clearTimeout(p.timer); });
    svg.addEventListener("click", () => { pinned = ""; hideTip(); });

    function line(a) {
      if (!a) return "";
      return a.task ? `${a.task}: ${a.step}` : a.step;
    }
    function where(room) { return room === "desk" ? "at its desk" : "in the " + (NAMES[room] || room).replace(/^Manager/, "manager"); }
    function pin(name) { pinned = pinned === name ? "" : name; pinned ? showTip(name) : hideTip(); }
    function showTip(name) {
      const p = people[name];
      if (!p || !p.info) return;
      tip.textContent = "";
      tip.append(h("strong", {}, cap(name)), h("span", { class: "muted small" }, " " + where(p.info.room)), h("div", {}, line(p.info)));
      tip.hidden = false;
      const box = p.p.g.getBoundingClientRect(), fb = floor.getBoundingClientRect();
      const left = Math.max(8, Math.min(fb.width - tip.offsetWidth - 8, box.left - fb.left + box.width / 2 - tip.offsetWidth / 2));
      tip.style.left = left + "px";
      tip.style.top = Math.max(4, box.top - fb.top - tip.offsetHeight - 6) + "px";
    }
    function hideTip() { tip.hidden = true; }

    function render(v) {
      rooms = v.rooms || [];
      roster = v.agents || [];
      build(roster.map(a => a.name));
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
      if (pinned) showTip(pinned);
      // The list under the floor says the same in words.
      who.textContent = "";
      if (!roster.length) who.append(h("div", {}, h("span", { class: "what sub" }, "No agents yet.")));
      for (const a of roster) {
        const look = team[a.name];
        who.append(h("div", { class: "click", onclick: () => { pinned = ""; pin(a.name); floor.scrollIntoView({ block: "nearest", behavior: "smooth" }); } },
          h("span", { class: "swatch", "data-colour": look?.colour || "" }),
          h("div", { class: "what" }, h("div", {}, h("strong", {}, cap(a.name)), " ", h("span", { class: "muted small" }, NAMES[a.room] || a.room)),
            h("div", { class: "sub" }, line(a)))));
      }
      for (const sw of who.querySelectorAll(".swatch")) sw.style.background = sw.dataset.colour;
      key.textContent = "";
      key.append(h("div", { class: "lines" }, rooms.map(r => h("div", {}, h("div", { class: "what" }, h("div", {}, h("strong", {}, r.name)), h("div", { class: "sub" }, r.about))))));
    }

    stream(() => "office/live", (event, data) => { if (event === "office") render(data); }, abort.signal, on => {
      status.textContent = on ? "Live" : "Reconnecting";
      status.className = "badge " + (on ? "ok" : "warn");
    });
  };
})();
