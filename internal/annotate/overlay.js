// The page side of annotate: an overlay to mark up the page, evaluated at
// document start via PreloadScript and as an async function body per call,
// with args and the secret prepended by Go.
//
// install() runs before any of the page's scripts. It keeps its state in a
// closure and captures every built-in it uses then, so a page patching a
// prototype later changes nothing for it. Its dispatcher sits on window
// under a per-run random key, non-configurable, and answers only to the
// secret. Its UI is in a closed shadow root on a host in the top layer:
// page CSS doesn't reach it and page JS can't read it. Its event listeners
// are on window in the capture phase, registered before the page's, so
// while it is open no event aimed at it reaches the page.
//
// start resolves once, with {status: "submit", annotation} or
// {status: "cancel"}; Go validates everything in it.
const call = typeof window[args.key] === "function" ? window[args.key] : install(args.key, secret);
if (args.op === "install") return true;
return call(secret, args);

function install(key, secret) {
  const apply = Reflect.apply;
  const defineProperty = Object.defineProperty;
  const ownDescriptor = Object.getOwnPropertyDescriptor;
  const Err = Error;
  const keys = Object.keys;
  const P = Promise;
  const min = Math.min, max = Math.max, round = Math.round, abs = Math.abs;
  const fn = (o, k) => o && o.prototype[k];
  const getter = (o, k) => {
    const d = o && ownDescriptor(o.prototype, k);
    return d && d.get;
  };
  const setter = (o, k) => {
    const d = o && ownDescriptor(o.prototype, k);
    return d && d.set;
  };
  const B = {
    __proto__: null,
    addListener: fn(EventTarget, "addEventListener"),
    removeListener: fn(EventTarget, "removeEventListener"),
    stopImmediate: fn(Event, "stopImmediatePropagation"),
    preventDefault: fn(Event, "preventDefault"),
    target: getter(Event, "target"),
    type: getter(Event, "type"),
    key: getter(KeyboardEvent, "key"),
    shiftKey: getter(KeyboardEvent, "shiftKey"),
    metaKey: getter(KeyboardEvent, "metaKey"),
    ctrlKey: getter(KeyboardEvent, "ctrlKey"),
    altKey: getter(KeyboardEvent, "altKey"),
    composing: getter(KeyboardEvent, "isComposing"),
    clientX: getter(MouseEvent, "clientX"),
    clientY: getter(MouseEvent, "clientY"),
    button: getter(MouseEvent, "button"),
    createElement: fn(Document, "createElement"),
    elementsFromPoint: fn(Document, "elementsFromPoint"),
    querySelectorAll: fn(Document, "querySelectorAll"),
    documentElement: getter(Document, "documentElement"),
    docTitle: getter(Document, "title"),
    shadowElementFromPoint: fn(ShadowRoot, "elementFromPoint"),
    shadowActive: getter(ShadowRoot, "activeElement"),
    attachShadow: fn(Element, "attachShadow"),
    setAttribute: fn(Element, "setAttribute"),
    removeAttribute: fn(Element, "removeAttribute"),
    getAttribute: fn(Element, "getAttribute"),
    closest: fn(Element, "closest"),
    remove: fn(Element, "remove"),
    rect: fn(Element, "getBoundingClientRect"),
    localName: getter(Element, "localName"),
    id: getter(Element, "id"),
    outerHTML: getter(Element, "outerHTML"),
    prevSibling: getter(Element, "previousElementSibling"),
    nextSibling: getter(Element, "nextElementSibling"),
    appendChild: fn(Node, "appendChild"),
    parentNode: getter(Node, "parentNode"),
    connected: getter(Node, "isConnected"),
    nodeType: getter(Node, "nodeType"),
    setText: setter(Node, "textContent"),
    editable: getter(HTMLElement, "isContentEditable"),
    showPopover: fn(HTMLElement, "showPopover"),
    textValue: getter(HTMLTextAreaElement, "value"),
    setTextValue: setter(HTMLTextAreaElement, "value"),
    setDisabled: setter(HTMLButtonElement, "disabled"),
    slice: fn(String, "slice"),
    trim: fn(String, "trim"),
    test: fn(RegExp, "test"),
    push: fn(Array, "push"),
    splice: fn(Array, "splice"),
    indexOf: fn(Array, "indexOf"),
    join: fn(Array, "join"),
  };
  const raf = window.requestAnimationFrame;
  const setTimer = window.setTimeout;
  const cssEscape = CSS.escape;
  const win = window, doc = document;
  const loc = location;
  const hrefGetter = ownDescriptor(loc, "href") && ownDescriptor(loc, "href").get;

  const HOST_STYLE = "all:initial !important;position:fixed !important;inset:0 !important;width:100vw !important;" +
  "height:100vh !important;max-width:none !important;max-height:none !important;margin:0 !important;" +
  "padding:0 !important;border:0 !important;background:transparent !important;overflow:visible !important;" +
  "z-index:2147483647 !important;display:block !important;pointer-events:auto !important;" +
  "visibility:visible !important;opacity:1 !important;transform:none !important;filter:none !important;" +
  "clip-path:none !important;contain:none !important;color-scheme:normal !important";

  const CSS_TEXT = `
:host{all:initial}
*{box-sizing:border-box;font:13px/1.4 -apple-system,BlinkMacSystemFont,"Segoe UI",system-ui,sans-serif}
[hidden]{display:none!important}
.layer{position:fixed;inset:0;cursor:crosshair;background:transparent}
.marks{position:fixed;inset:0;pointer-events:none}
.box{position:fixed;pointer-events:none;border-radius:4px}
.hover{outline:1.5px dashed var(--accent);background:color-mix(in srgb,var(--accent) 8%,transparent)}
.picked{outline:2px solid var(--accent);background:color-mix(in srgb,var(--accent) 14%,transparent)}
.region{outline:2px dashed var(--accent);background:color-mix(in srgb,var(--accent) 10%,transparent)}
.tag{position:absolute;left:0;top:-20px;padding:1px 6px;border-radius:4px;background:var(--accent);
  color:var(--accent-text);font:11px/16px ui-monospace,SFMono-Regular,Menlo,monospace;white-space:nowrap}
.panel{position:fixed;left:50%;bottom:16px;transform:translateX(-50%);width:min(560px,calc(100vw - 32px));
  display:flex;flex-direction:column;gap:8px;padding:10px;border-radius:12px;background:var(--surface);
  color:var(--text);border:1px solid var(--border);box-shadow:0 12px 32px rgba(0,0,0,.35);cursor:default}
.row{display:flex;align-items:center;gap:6px}
.count{flex:1;color:var(--muted);font-size:12px;padding:0 4px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
button{appearance:none;border:1px solid var(--border);background:transparent;color:var(--text);border-radius:7px;
  padding:4px 10px;cursor:pointer;white-space:pre}
button:hover{background:color-mix(in srgb,var(--text) 8%,transparent)}
button.tool[aria-pressed=true]{background:color-mix(in srgb,var(--accent) 22%,transparent);border-color:var(--accent)}
button.ghost{border-color:transparent;color:var(--muted)}
button.send{background:var(--accent);border-color:var(--accent);color:var(--accent-text);align-self:stretch}
button.send:disabled{opacity:.45;cursor:default}
textarea{flex:1;resize:none;min-height:40px;max-height:140px;padding:6px 8px;border-radius:7px;
  border:1px solid var(--border);background:color-mix(in srgb,var(--text) 5%,transparent);color:var(--text);outline:none}
textarea:focus{border-color:var(--accent)}
`;

  // The open overlay, or null.
  let ui = null;

  function dispatch(s, a) {
    if (s !== secret) throw new Err("annotate: denied");
    if (a.op === "start") return start(a);
    if (a.op === "stop") {
      finish({ __proto__: null, status: "cancel" });
      return true;
    }
    throw new Err("annotate: unknown op");
  }
  defineProperty(win, key, { value: dispatch, enumerable: false, configurable: false, writable: false });

  // The events the overlay takes while open. Listening from install, in
  // the capture phase on window, it hears each before any listener the
  // page adds.
  const pointerTypes = ["pointerdown", "pointermove", "pointerup", "pointercancel", "mousedown", "mousemove", "mouseup",
    "click", "dblclick", "auxclick", "contextmenu", "touchstart", "touchmove", "touchend"];
  const keyTypes = ["keydown", "keyup", "keypress", "beforeinput", "input", "compositionstart", "compositionupdate",
    "compositionend", "focusin", "focusout", "paste", "copy", "cut"];
  for (let i = 0; i < pointerTypes.length; i++) apply(B.addListener, win, [pointerTypes[i], onPointer, true]);
  for (let i = 0; i < keyTypes.length; i++) apply(B.addListener, win, [keyTypes[i], onKey, true]);
  apply(B.addListener, win, ["pagehide", () => finish({ __proto__: null, status: "cancel" }), true]);

  function stopEvent(e, prevent) {
    apply(B.stopImmediate, e, []);
    if (prevent) apply(B.preventDefault, e, []);
  }

  function el(tag, attrs, text) {
    const n = apply(B.createElement, doc, [tag]);
    const ks = keys(attrs);
    for (let i = 0; i < ks.length; i++) apply(B.setAttribute, n, [ks[i], attrs[ks[i]]]);
    if (text !== undefined) apply(B.setText, n, [text]);
    return n;
  }

  function color(v, fallback) {
    return typeof v === "string" && apply(B.test, /^[#a-zA-Z0-9(),.\s%]{1,40}$/, [v]) ? v : fallback;
  }

  function clip(s, n) {
    s = typeof s === "string" ? s : "";
    return s.length > n ? apply(B.slice, s, [0, n]) : s;
  }

  function start(a) {
    finish({ __proto__: null, status: "cancel" });
    const root = apply(B.documentElement, doc, []);
    if (!root) throw new Err("annotate: the page has no document element");
    const th = a.theme || {};
    const lim = a.limits || {};

    const host = el("nova-annotate-overlay", {});
    apply(B.setAttribute, host, ["style", HOST_STYLE]);
    const shadow = apply(B.attachShadow, host, [{ mode: "closed" }]);
    const style = el("style", {}, ":host{--accent:" + color(th.accent, "#7c6cff") +
      ";--accent-text:" + color(th.accentText, "#ffffff") +
      ";--surface:" + color(th.surface, "#1b1b1f") +
      ";--text:" + color(th.text, "#ededef") +
      ";--muted:" + color(th.muted, "#9a9aa3") +
      ";--border:" + color(th.border, "rgba(255,255,255,.12)") + "}" + CSS_TEXT);
    const layer = el("div", { class: "layer" });
    const marks = el("div", { class: "marks" });
    const hover = el("div", { class: "box hover", hidden: "" });
    const hoverLabel = el("span", { class: "tag" });
    apply(B.appendChild, hover, [hoverLabel]);
    const draft = el("div", { class: "box region", hidden: "" });
    const panel = el("div", { class: "panel", "data-ui": "" });
    const tools = el("div", { class: "row" });
    const selectBtn = el("button", { "data-action": "select", class: "tool", title: "Select an element (V)" }, "Select  V");
    const regionBtn = el("button", { "data-action": "region", class: "tool", title: "Draw a region (R)" }, "Region  R");
    const count = el("span", { class: "count" }, "Click an element or switch to Region");
    const cancelBtn = el("button", { "data-action": "cancel", class: "ghost", title: "Cancel (Esc)" }, "Cancel  Esc");
    apply(B.appendChild, tools, [selectBtn]);
    apply(B.appendChild, tools, [regionBtn]);
    apply(B.appendChild, tools, [count]);
    apply(B.appendChild, tools, [cancelBtn]);
    const editor = el("div", { class: "row" });
    const comment = el("textarea", { rows: "2", placeholder: "Describe the change…", maxlength: String(lim.comment || 4000) });
    const sendBtn = el("button", { "data-action": "send", class: "send", title: "Add to chat (Enter)" }, "Add to chat");
    apply(B.appendChild, editor, [comment]);
    apply(B.appendChild, editor, [sendBtn]);
    apply(B.appendChild, panel, [tools]);
    apply(B.appendChild, panel, [editor]);
    apply(B.appendChild, shadow, [style]);
    apply(B.appendChild, shadow, [layer]);
    apply(B.appendChild, shadow, [marks]);
    apply(B.appendChild, shadow, [hover]);
    apply(B.appendChild, shadow, [draft]);
    apply(B.appendChild, shadow, [panel]);
    apply(B.appendChild, root, [host]);
    // The top layer puts it above the page's own dialogs and popovers.
    if (B.showPopover) {
      try {
        apply(B.setAttribute, host, ["popover", "manual"]);
        apply(B.showPopover, host, []);
      } catch (_) {}
    }

    let resolve;
    const done = new P((r) => { resolve = r; });
    ui = {
      __proto__: null, host, shadow, marks, hover, hoverLabel, draft, panel, comment, count, selectBtn, regionBtn,
      sendBtn, resolve, lim, tool: "select", elements: [], regions: [], drag: null,
    };
    apply(B.addListener, win, ["scroll", layout, { capture: true, passive: true }]);
    apply(B.addListener, win, ["resize", layout, { passive: true }]);
    setTool("select");
    refresh();
    return done;
  }

  // finish closes the overlay, if open, settling start's promise with
  // answer once the page has painted without it, so a screenshot taken
  // next shows the page alone.
  function finish(answer) {
    const u = ui;
    if (!u) return;
    ui = null;
    apply(B.removeListener, win, ["scroll", layout, { capture: true, passive: true }]);
    apply(B.removeListener, win, ["resize", layout, { passive: true }]);
    apply(B.remove, u.host, []);
    let settled = false;
    const settle = () => {
      if (!settled) {
        settled = true;
        u.resolve(answer);
      }
    };
    // A hidden page may never paint: the timer settles it anyway.
    apply(raf, win, [() => apply(raf, win, [settle])]);
    apply(setTimer, win, [settle, 150]);
  }

  function setTool(t) {
    const u = ui;
    u.tool = t;
    apply(B.setAttribute, u.selectBtn, ["aria-pressed", t === "select" ? "true" : "false"]);
    apply(B.setAttribute, u.regionBtn, ["aria-pressed", t === "region" ? "true" : "false"]);
    apply(B.setAttribute, u.hover, ["hidden", ""]);
  }

  function refresh() {
    const u = ui;
    const n = u.elements.length + u.regions.length;
    apply(B.setText, u.count, [n === 0 ? (u.tool === "select" ? "Click an element" : "Drag a region") :
      n + (n === 1 ? " mark" : " marks")]);
    apply(B.setDisabled, u.sendBtn, [n === 0]);
    layout();
  }

  // layout places the marks where their elements and regions now show:
  // run on a change, a scroll or a resize, never on a timer.
  function layout() {
    const u = ui;
    if (!u) return;
    apply(B.setText, u.marks, [""]);
    let i = 0;
    while (i < u.elements.length) {
      const e = u.elements[i];
      if (!apply(B.connected, e, [])) {
        apply(B.splice, u.elements, [i, 1]);
        continue;
      }
      placeBox(apply(B.appendChild, u.marks, [el("div", { class: "box picked" })]), apply(B.rect, e, []));
      i++;
    }
    const sx = win.scrollX, sy = win.scrollY;
    for (let j = 0; j < u.regions.length; j++) {
      const r = u.regions[j];
      placeBox(apply(B.appendChild, u.marks, [el("div", { class: "box region" })]),
        { left: r.x - sx, top: r.y - sy, width: r.width, height: r.height });
    }
  }

  function placeBox(box, r) {
    apply(B.setAttribute, box, ["style", "left:" + r.left + "px;top:" + r.top + "px;width:" + r.width +
      "px;height:" + r.height + "px"]);
  }

  // pageElementAt is the page's element at a point, under the overlay.
  function pageElementAt(x, y) {
    const all = apply(B.elementsFromPoint, doc, [x, y]);
    for (let i = 0; i < all.length; i++) {
      const n = all[i];
      if (n !== ui.host && n !== apply(B.documentElement, doc, [])) return n;
    }
    return null;
  }

  function onPointer(e) {
    const u = ui;
    if (!u || apply(B.target, e, []) !== u.host) return;
    stopEvent(e, false);
    const type = apply(B.type, e, []);
    if (type[0] === "t") return; // touch: pointer events stand for it
    const x = apply(B.clientX, e, []), y = apply(B.clientY, e, []);
    const inner = apply(B.shadowElementFromPoint, u.shadow, [x, y]);
    const inPanel = inner && apply(B.closest, inner, ["[data-ui]"]);
    if (inPanel) {
      apply(B.setAttribute, u.hover, ["hidden", ""]);
      if (type === "click") {
        const btn = apply(B.closest, inner, ["[data-action]"]);
        if (btn) act(apply(B.getAttribute, btn, ["data-action"]));
      }
      return; // the panel's own defaults: focus, caret, selection
    }
    apply(B.preventDefault, e, []);
    if (u.tool === "select") pointSelect(type, x, y, e);
    else pointRegion(type, x, y);
  }

  function pointSelect(type, x, y, e) {
    const u = ui;
    if (type === "pointermove") {
      const t = pageElementAt(x, y);
      if (!t) {
        apply(B.setAttribute, u.hover, ["hidden", ""]);
        return;
      }
      placeBox(u.hover, apply(B.rect, t, []));
      apply(B.removeAttribute, u.hover, ["hidden"]);
      apply(B.setText, u.hoverLabel, [apply(B.localName, t, [])]);
      return;
    }
    if (type !== "click" || apply(B.button, e, []) !== 0) return;
    const t = pageElementAt(x, y);
    if (!t) return;
    const at = apply(B.indexOf, u.elements, [t]);
    if (at >= 0) apply(B.splice, u.elements, [at, 1]);
    else if (u.elements.length < (u.lim.elements || 20)) apply(B.push, u.elements, [t]);
    refresh();
  }

  function pointRegion(type, x, y) {
    const u = ui;
    if (type === "pointerdown") {
      u.drag = { x, y };
    } else if (type === "pointermove" && u.drag) {
      const d = u.drag;
      placeBox(u.draft, { left: min(d.x, x), top: min(d.y, y), width: abs(x - d.x), height: abs(y - d.y) });
      apply(B.removeAttribute, u.draft, ["hidden"]);
    } else if ((type === "pointerup" || type === "pointercancel") && u.drag) {
      const d = u.drag;
      u.drag = null;
      apply(B.setAttribute, u.draft, ["hidden", ""]);
      const w = abs(x - d.x), h = abs(y - d.y);
      if (type === "pointerup" && w >= 4 && h >= 4 && u.regions.length < (u.lim.regions || 20)) {
        apply(B.push, u.regions, [{ x: min(d.x, x) + win.scrollX, y: min(d.y, y) + win.scrollY, width: w, height: h }]);
        refresh();
      }
    }
  }

  function act(action) {
    if (action === "cancel") finish({ __proto__: null, status: "cancel" });
    else if (action === "send") submit();
    else if (action === "select" || action === "region") {
      setTool(action);
      refresh();
    }
  }

  function onKey(e) {
    const u = ui;
    if (!u) return;
    const ours = apply(B.target, e, []) === u.host;
    const type = apply(B.type, e, []);
    if (type !== "keydown") {
      if (ours) stopEvent(e, false);
      return;
    }
    const k = apply(B.key, e, []);
    if (k === "Escape") {
      stopEvent(e, true);
      finish({ __proto__: null, status: "cancel" });
      return;
    }
    if (!ours) {
      // Focus is still in the page, as no click moves it to the overlay:
      // the tool keys work unless the page's focus is a text field.
      if (!editable(apply(B.target, e, [])) && toolKey(e, k)) stopEvent(e, true);
      return;
    }
    stopEvent(e, false);
    const typing = apply(B.shadowActive, u.shadow, []) === u.comment;
    if (typing) {
      if (k === "Enter" && !apply(B.shiftKey, e, []) && !apply(B.composing, e, [])) {
        apply(B.preventDefault, e, []);
        submit();
      }
      return;
    }
    if (toolKey(e, k)) apply(B.preventDefault, e, []);
  }

  // toolKey switches tools on V and R, reporting whether it did.
  function toolKey(e, k) {
    if (apply(B.metaKey, e, []) || apply(B.ctrlKey, e, []) || apply(B.altKey, e, [])) return false;
    if (k === "v" || k === "V") act("select");
    else if (k === "r" || k === "R") act("region");
    else return false;
    return true;
  }

  function editable(t) {
    if (!t || apply(B.nodeType, t, []) !== 1) return false;
    const n = apply(B.localName, t, []);
    if (n === "input" || n === "textarea" || n === "select") return true;
    try {
      return !!apply(B.editable, t, []);
    } catch (_) {
      return false; // not an HTMLElement
    }
  }

  function submit() {
    const u = ui;
    if (!u || u.elements.length + u.regions.length === 0) return;
    const lim = u.lim;
    const elements = [];
    for (let i = 0; i < u.elements.length; i++) {
      const e = u.elements[i];
      const r = apply(B.rect, e, []);
      apply(B.push, elements, [{
        selector: clip(selectorOf(e), lim.selector || 512),
        tag: clip(apply(B.localName, e, []), 64),
        html: clip(apply(B.outerHTML, e, []), lim.html || 2000),
        rect: { __proto__: null, x: r.left, y: r.top, width: r.width, height: r.height },
        __proto__: null,
      }]);
    }
    const sx = win.scrollX, sy = win.scrollY;
    const regions = [];
    for (let i = 0; i < u.regions.length; i++) {
      const r = u.regions[i];
      apply(B.push, regions, [{ __proto__: null, x: r.x - sx, y: r.y - sy, width: r.width, height: r.height }]);
    }
    finish({
      __proto__: null,
      status: "submit",
      annotation: {
        __proto__: null,
        url: clip(hrefGetter ? apply(hrefGetter, loc, []) : "", lim.url || 2048),
        title: clip(apply(B.docTitle, doc, []), lim.title || 300),
        comment: clip(apply(B.trim, apply(B.textValue, u.comment, []), []), lim.comment || 4000),
        viewport: { __proto__: null, width: win.innerWidth, height: win.innerHeight },
        elements,
        regions,
      },
    });
  }

  // selectorOf is a CSS selector for e: its id when that is unique, else
  // a path of tags and positions up to an ancestor with a unique id, the
  // root of its tree, or six steps.
  function selectorOf(e) {
    const parts = [];
    let n = e;
    for (let depth = 0; n && apply(B.nodeType, n, []) === 1 && depth < 6; depth++) {
      const id = apply(B.id, n, []);
      if (id) {
        const sel = "#" + cssEscape(id);
        let unique = false;
        try {
          unique = apply(B.querySelectorAll, doc, [sel]).length === 1;
        } catch (_) {}
        if (unique) {
          apply(B.push, parts, [sel]);
          break;
        }
      }
      const tag = apply(B.localName, n, []);
      let nth = 1, same = false;
      for (let s = apply(B.prevSibling, n, []); s; s = apply(B.prevSibling, s, [])) {
        if (apply(B.localName, s, []) === tag) nth++;
      }
      for (let s = apply(B.nextSibling, n, []); s && !same; s = apply(B.nextSibling, s, [])) {
        if (apply(B.localName, s, []) === tag) same = true;
      }
      apply(B.push, parts, [nth > 1 || same ? tag + ":nth-of-type(" + nth + ")" : tag]);
      if (tag === "html" || tag === "body") break;
      n = apply(B.parentNode, n, []);
    }
    let out = "";
    for (let i = parts.length - 1; i >= 0; i--) out += (out ? " > " : "") + parts[i];
    return out;
  }

  return dispatch;
}
