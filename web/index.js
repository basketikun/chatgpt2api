import Alpine from "alpinejs";
import dayjs from "dayjs";
import { EventSourceParserStream } from "eventsource-parser/stream";

/* ---------- 请求与登录态 ---------- */
const SESSION_KEY = "chatgpt2api_session";
const THEME_KEY = "chatgpt2api_theme";
const THEME_MODES = ["system", "light", "dark"];
const THEME_OPTIONS = [
  { value: "system", label: "跟随系统", icon: "monitor" },
  { value: "light", label: "浅色", icon: "sun" },
  { value: "dark", label: "深色", icon: "moon" },
];
const colorSchemeQuery = matchMedia("(prefers-color-scheme: dark)");

function readThemeMode() {
  try {
    const stored = localStorage.getItem(THEME_KEY);
    return THEME_MODES.includes(stored) ? stored : "system";
  } catch {
    return "system";
  }
}

function applyTheme(mode) {
  const resolved = mode === "system" ? (colorSchemeQuery.matches ? "dark" : "light") : mode;
  const root = document.documentElement;
  root.dataset.theme = resolved;
  root.dataset.themeMode = mode;
  root.style.colorScheme = resolved;
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) meta.setAttribute("content", resolved === "dark" ? "#161618" : "#ffffff");
  return resolved;
}

const session = {
  get: () => JSON.parse(localStorage.getItem(SESSION_KEY)),
  set: (value) => localStorage.setItem(SESSION_KEY, JSON.stringify(value)),
  clear: () => localStorage.removeItem(SESSION_KEY),
};

function errorText(value) {
  if (typeof value === "string") return value;
  if (!value || typeof value !== "object") return "";
  return typeof value.message === "string" ? value.message : errorText(value.error);
}

async function send(path, { method = "GET", body, headers = {}, key = session.get()?.key, signal } = {}) {
  const json = body !== undefined && !(body instanceof FormData);
  const response = await fetch(path, {
    method,
    signal,
    headers: { ...(key ? { Authorization: `Bearer ${key}` } : {}), ...(json ? { "Content-Type": "application/json" } : {}), ...headers },
    body: json ? JSON.stringify(body) : body,
  });
  if (response.status === 401 && path !== "/auth/login") {
    session.clear();
    location.replace("/login");
    return new Promise(() => {});
  }
  if (!response.ok) {
    const payload = await response.json().catch(() => ({}));
    const error = new Error(errorText(payload.detail) || errorText(payload.error) || payload.message || `请求失败（${response.status}）`);
    error.status = response.status;
    throw error;
  }
  return response;
}

/** 发送请求并解析 JSON 响应；options 支持 method / body / headers / key / signal。 */
async function api(path, options) {
  return (await send(path, options)).json();
}

/** 获取二进制响应，用于音频与压缩包下载。 */
api.blob = async (path, options) => (await send(path, options)).blob();

/** 以 SSE 方式读取流式响应，逐条回调解析后的事件。 */
api.stream = async (path, body, onEvent) => {
  const response = await send(path, { method: "POST", body });
  const reader = response.body.pipeThrough(new TextDecoderStream()).pipeThrough(new EventSourceParserStream()).getReader();
  while (true) {
    const { done, value } = await reader.read();
    if (done || value.data === "[DONE]") return;
    const event = JSON.parse(value.data);
    if (event.error) throw new Error(errorText(event.error));
    onEvent(event);
  }
};

/* ---------- 通用函数与组件 ---------- */
/* ---------- 格式化 ---------- */
const fmtTime = (value) => value ? dayjs(value).format("YYYY-MM-DD HH:mm:ss") : "—";
const fmtShort = (value) => value ? dayjs(value).format("MM-DD HH:mm") : "—";
const fmtNumber = (value) => new Intl.NumberFormat("zh-CN").format(value);

function fmtBytes(bytes) {
  const index = bytes === 0 ? 0 : Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), 4);
  return `${new Intl.NumberFormat("zh-CN", { maximumFractionDigits: 1 }).format(bytes / 1024 ** index)} ${["B", "KB", "MB", "GB", "TB"][index]}`;
}

function fmtDuration(ms) {
  if (typeof ms !== "number") return "—";
  if (ms < 1000) return `${ms} ms`;
  if (ms < 60000) return `${(ms / 1000).toFixed(1)} s`;
  return `${Math.floor(ms / 60000)}m ${Math.floor(ms % 60000 / 1000)}s`;
}

/* ---------- 文件与下载 ---------- */
const readDataUrl = (file) => new Promise((resolve, reject) => {
  const reader = new FileReader();
  reader.onload = () => resolve(reader.result);
  reader.onerror = () => reject(reader.error);
  reader.readAsDataURL(file);
});

const isUploadUrl = (url) => typeof url === "string" && url.startsWith("/api/uploads/");

async function uploadImage(file) {
  const form = new FormData();
  form.append("file", file, file.name || "image.png");
  return api("/api/uploads", { method: "POST", body: form });
}

async function urlToFile(url, name) {
  const blob = await (await fetch(url)).blob();
  return new File([blob], name, { type: blob.type });
}

function saveBlob(blob, name) {
  const url = URL.createObjectURL(blob);
  const link = Object.assign(document.createElement("a"), { href: url, download: name });
  document.body.append(link);
  link.click();
  link.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

/** 生成唯一 ID。crypto.randomUUID 只在安全上下文（HTTPS、localhost）可用，HTTP 访问时降级。 */
function uid() {
  if (globalThis.crypto?.randomUUID) return crypto.randomUUID();
  const bytes = new Uint8Array(16);
  if (globalThis.crypto?.getRandomValues) crypto.getRandomValues(bytes);
  else for (let index = 0; index < bytes.length; index++) bytes[index] = Math.floor(Math.random() * 256);
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

/** 复制文本。navigator.clipboard 同样只在安全上下文可用，HTTP 访问时退回 execCommand。 */
async function writeClipboard(text) {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return;
    } catch {
      // 权限被拒或页面不是安全上下文时退回下面的兜底方案
    }
  }
  const area = Object.assign(document.createElement("textarea"), { value: text });
  area.setAttribute("readonly", "");
  area.style.position = "fixed";
  area.style.opacity = "0";
  document.body.append(area);
  area.select();
  const copied = document.execCommand("copy");
  area.remove();
  if (!copied) throw new Error("当前浏览器不支持复制，请手动选择文本复制");
}

/* ---------- 反馈 ---------- */
/** 只在失败、需要等待或需要用户处理时调用，成功状态由界面变化体现。 */
function toast(text, type = "error", icon = "") {
  const store = Alpine.store("toast");
  const item = { id: uid(), text, type, icon };
  store.items.push(item);
  setTimeout(() => store.items.splice(store.items.indexOf(item), 1), type === "error" ? 6000 : 4000);
}

/** 确认弹窗，返回用户是否确认。 */
function confirmDialog({ title, text = "", ok = "确认", danger = true }) {
  return new Promise((resolve) => Object.assign(Alpine.store("confirm"), { open: true, title, text, ok, danger, resolve }));
}

/** 打开全屏图片查看器，images 为 { src, meta, prompt } 数组。 */
function lightbox(images, index) {
  const store = Alpine.store("lightbox");
  clearTimeout(store._copyTimer);
  Object.assign(store, { images, index, zoom: false, copied: false, open: true });
}

/** 复制文本，并让触发元素短暂高亮作为反馈。 */
async function copyText(text, el) {
  await writeClipboard(text);
  el.animate([{ background: "var(--color-success-soft)" }, { background: "transparent" }], { duration: 800 });
}

let markdownLib;
/** Markdown 渲染：按需加载 marked 与 DOMPurify。 */
async function markdown(text) {
  markdownLib ??= Promise.all([import("marked"), import("dompurify")]);
  const [{ marked }, { default: purify }] = await markdownLib;
  return purify.sanitize(marked.parse(text, { breaks: true }));
}

/* ---------- Web Components ---------- */
customElements.define("ui-icon", class extends HTMLElement {
  static observedAttributes = ["name"];
  attributeChangedCallback() {
    this.innerHTML = `<svg aria-hidden="true"><use href="#${this.getAttribute("name")}"></use></svg>`;
  }
});

/** 把浮层定位到触发按钮下方，空间不足时改为上方；支持右对齐以避免超出视口边界。 */
function anchor(button, panel, height, { align = "left", minWidth = true } = {}) {
  const rect = button.getBoundingClientRect();
  const panelHeight = panel.offsetHeight ? Math.min(height, panel.offsetHeight) : height;
  const spaceBelow = innerHeight - rect.bottom - 8;
  const spaceAbove = rect.top - 8;
  const above = spaceBelow < panelHeight && spaceAbove > spaceBelow;
  const width = minWidth ? Math.max(panel.offsetWidth, rect.width) : panel.offsetWidth;
  const rawLeft = align === "right" ? rect.right - width : rect.left;
  Object.assign(panel.style, {
    minWidth: minWidth ? `${rect.width}px` : "",
    left: `${Math.max(8, Math.min(rawLeft, innerWidth - width - 8))}px`,
    top: above ? "auto" : `${Math.max(8, rect.bottom + 4)}px`,
    bottom: above ? `${Math.max(8, innerHeight - rect.top + 4)}px` : "auto",
  });
}

/* ---------- Popover 兼容层（Safari < 17 降级） ---------- */
const supportsPopover = typeof HTMLElement.prototype.showPopover === "function";
const popoverMeta = new WeakMap();
const openPopovers = [];

function isPopoverOpen(el) {
  if (!el) return false;
  return supportsPopover ? el.matches(":popover-open") : el.hasAttribute("data-popover-open");
}

function getPopoverType(el) {
  const attr = el?.getAttribute("popover");
  if (attr === null || attr === undefined) return null;
  return attr.toLowerCase() === "manual" ? "manual" : "auto";
}

function dispatchPopoverEvent(el, type, oldState, newState) {
  const event = new Event(type, { cancelable: type === "beforetoggle" });
  event.oldState = oldState;
  event.newState = newState;
  return el.dispatchEvent(event);
}

function hideFallbackPopover(el) {
  if (!el || !el.hasAttribute("data-popover-open")) return false;
  dispatchPopoverEvent(el, "beforetoggle", "open", "closed");
  el.removeAttribute("data-popover-open");
  const index = openPopovers.indexOf(el);
  if (index !== -1) openPopovers.splice(index, 1);
  const meta = popoverMeta.get(el);
  if (meta?.hostDialog && meta.onDialogClose) {
    meta.hostDialog.removeEventListener("close", meta.onDialogClose);
    meta.hostDialog = null;
    meta.onDialogClose = null;
  }
  if (meta?.homeParent) {
    const parent = meta.homeParent;
    const ref = meta.homeNextSibling;
    meta.homeParent = null;
    meta.homeNextSibling = null;
    if (el.parentNode !== parent) {
      if (parent.isConnected || meta.owner === parent) {
        parent.insertBefore(el, ref?.parentNode === parent ? ref : null);
      } else {
        el.remove();
      }
    }
  }
  dispatchPopoverEvent(el, "toggle", "open", "closed");
  return false;
}

function showFallbackPopover(el) {
  if (!el) return false;
  if (el.hasAttribute("data-popover-open")) return true;
  if (getPopoverType(el) === "auto") {
    for (const other of [...openPopovers]) {
      if (other !== el && getPopoverType(other) === "auto" && !other.contains(el)) {
        hideFallbackPopover(other);
      }
    }
  }
  if (!dispatchPopoverEvent(el, "beforetoggle", "closed", "open")) return false;
  let meta = popoverMeta.get(el);
  if (!meta) {
    meta = {};
    popoverMeta.set(el, meta);
  }
  const trigger = meta.trigger;
  const hostDialog = trigger?.closest("dialog[open]") || el.closest("dialog[open]") || null;
  const targetHost = hostDialog || document.body;
  if (el.parentNode !== targetHost) {
    if (!meta.homeParent) {
      meta.homeParent = meta.owner || el.parentNode;
      meta.homeNextSibling = el.nextSibling;
    }
    targetHost.appendChild(el);
  }
  if (hostDialog) {
    if (meta.hostDialog && meta.onDialogClose) meta.hostDialog.removeEventListener("close", meta.onDialogClose);
    meta.hostDialog = hostDialog;
    meta.onDialogClose = () => hideFallbackPopover(el);
    hostDialog.addEventListener("close", meta.onDialogClose);
  }
  el.setAttribute("data-popover-open", "");
  if (!openPopovers.includes(el)) openPopovers.push(el);
  dispatchPopoverEvent(el, "toggle", "closed", "open");
  return true;
}

function toggleFallbackPopover(el, force) {
  const open = isPopoverOpen(el);
  if (force === undefined) return open ? hideFallbackPopover(el) : showFallbackPopover(el);
  if (force) return open ? true : showFallbackPopover(el);
  return open ? hideFallbackPopover(el) : false;
}

function bindPopover(panel, trigger, owner, anchorHeight = 320, anchorOptions = null) {
  panel.setAttribute("popover", "auto");
  if (!supportsPopover) popoverMeta.set(panel, { trigger, owner, anchorHeight, anchorOptions });
}

function updatePopoverTrigger(panel, trigger) {
  if (supportsPopover || !panel) return;
  const meta = popoverMeta.get(panel);
  if (meta) meta.trigger = trigger;
}

function cleanupPopover(panel) {
  if (supportsPopover || !panel) return;
  hideFallbackPopover(panel);
  const meta = popoverMeta.get(panel);
  if (meta?.owner && panel.parentNode !== meta.owner) {
    meta.owner.appendChild(panel);
  } else if (!meta?.owner && panel.parentNode) {
    panel.remove();
  }
}

if (!supportsPopover) {
  document.documentElement.classList.add("no-popover");
  Object.defineProperties(HTMLElement.prototype, {
    showPopover: { configurable: true, writable: true, value() { showFallbackPopover(this); } },
    hidePopover: { configurable: true, writable: true, value() { hideFallbackPopover(this); } },
    togglePopover: { configurable: true, writable: true, value(force) { return toggleFallbackPopover(this, force); } },
  });

  const handleOutsideInteraction = (event) => {
    if (!openPopovers.length) return;
    const path = typeof event.composedPath === "function" ? event.composedPath() : [];
    for (const panel of [...openPopovers]) {
      if (getPopoverType(panel) !== "auto") continue;
      const meta = popoverMeta.get(panel);
      const inPanel = path.includes(panel) || (event.target instanceof Node && panel.contains(event.target));
      const inTrigger = meta?.trigger && (path.includes(meta.trigger) || (event.target instanceof Node && meta.trigger.contains(event.target)));
      if (!inPanel && !inTrigger) hideFallbackPopover(panel);
    }
  };
  document.addEventListener("pointerdown", handleOutsideInteraction, true);
  document.addEventListener("click", handleOutsideInteraction, true);

  let recentEscapeDialog = null;
  let recentEscapeTimer = 0;
  window.addEventListener("keydown", (event) => {
    if (event.key !== "Escape" || !openPopovers.length) return;
    for (let i = openPopovers.length - 1; i >= 0; i--) {
      const panel = openPopovers[i];
      if (getPopoverType(panel) !== "auto") continue;
      const meta = popoverMeta.get(panel);
      const dialog = meta?.hostDialog || panel.closest("dialog[open]");
      event.preventDefault();
      event.stopPropagation();
      if (dialog) {
        recentEscapeDialog = dialog;
        clearTimeout(recentEscapeTimer);
        recentEscapeTimer = setTimeout(() => { recentEscapeDialog = null; }, 0);
      }
      hideFallbackPopover(panel);
      if (meta?.trigger?.isConnected) meta.trigger.focus({ preventScroll: true });
      return;
    }
  }, true);

  document.addEventListener("cancel", (event) => {
    if (recentEscapeDialog && event.target === recentEscapeDialog) {
      event.preventDefault();
      recentEscapeDialog = null;
    }
  }, true);

  const repositionOrClosePopovers = (event) => {
    if (!openPopovers.length) return;
    const scrollTarget = event?.type === "scroll" ? event.target : null;
    for (const panel of [...openPopovers]) {
      if (scrollTarget && (scrollTarget === panel || (scrollTarget instanceof Node && panel.contains(scrollTarget)))) continue;
      const meta = popoverMeta.get(panel);
      const trigger = meta?.trigger;
      if (!trigger || !trigger.isConnected) {
        hideFallbackPopover(panel);
        continue;
      }
      const rect = trigger.getBoundingClientRect();
      const box = trigger.closest(".modal-box") || trigger.closest(".table-wrap");
      const boxRect = box ? box.getBoundingClientRect() : null;
      const bounds = {
        top: Math.max(0, boxRect ? boxRect.top : 0),
        bottom: Math.min(innerHeight, boxRect ? boxRect.bottom : innerHeight),
        left: Math.max(0, boxRect ? boxRect.left : 0),
        right: Math.min(innerWidth, boxRect ? boxRect.right : innerWidth),
      };
      const visible = (rect.width > 0 || rect.height > 0)
        && rect.bottom > bounds.top && rect.top < bounds.bottom
        && rect.right > bounds.left && rect.left < bounds.right;
      if (!visible) hideFallbackPopover(panel);
      else anchor(trigger, panel, meta?.anchorHeight || 320, meta?.anchorOptions || undefined);
    }
  };
  document.addEventListener("scroll", repositionOrClosePopovers, true);
  window.addEventListener("resize", repositionOrClosePopovers);
}

/** 模型标签：显示 GPT 图标与模型名称，点击复制。 */
customElements.define("ui-model", class extends HTMLElement {
  static observedAttributes = ["name"];
  attributeChangedCallback() {
    const name = this.getAttribute("name");
    this.innerHTML = `<button type="button" class="model-chip" title="点击复制"><ui-icon name="openai" class="icon-sm"></ui-icon><span class="truncate"></span></button>`;
    this.querySelector("span").textContent = name;
    this.firstChild.onclick = () => writeClipboard(name).then(() => toast(`已复制 ${name}`, "success", "openai"), (error) => toast(error.message));
  }
});

/**
 * 下拉选择：替代浏览器原生选择面板。用法 <ui-select x-model="value"><option value="a">A</option></ui-select>，
 * 选项可由 x-for 生成；支持 placeholder、disabled、variant="ghost"、block 类，以及 multiple（值为数组，可多选）。
 */
customElements.define("ui-select", class extends HTMLElement {
  static observedAttributes = ["disabled", "placeholder"];
  #value = "";

  connectedCallback() {
    if (this.button) return;
    this.button = Object.assign(document.createElement("button"), { type: "button" });
    this.label = document.createElement("span");
    this.label.className = "truncate";
    this.button.append(this.label, Object.assign(document.createElement("ui-icon"), { className: "icon-sm text-subtle" }));
    this.button.lastChild.setAttribute("name", "chevron-down");
    this.panel = Object.assign(document.createElement("div"), { className: "dropdown-popover" });
    bindPopover(this.panel, this.button, this, 320);
    this.append(this.button, this.panel);
    let wasOpenOnPointerDown = false;
    this.button.addEventListener("pointerdown", () => {
      wasOpenOnPointerDown = isPopoverOpen(this.panel);
    });
    this.button.addEventListener("click", () => {
      const skipReopen = wasOpenOnPointerDown;
      wasOpenOnPointerDown = false;
      if (skipReopen) {
        if (isPopoverOpen(this.panel)) this.panel.hidePopover();
        return;
      }
      if (this.panel.togglePopover()) anchor(this.button, this.panel, 320);
    });
    new MutationObserver((records) => records.some((record) => {
      if (this.button.contains(record.target) || this.panel.contains(record.target)) return false;
      if (record.type === "childList" && [...record.addedNodes, ...record.removedNodes].every((node) => node === this.panel)) return false;
      return true;
    }) && this.render()).observe(this, { childList: true, subtree: true, characterData: true, attributeFilter: ["value", "title", "data-meta"] });
    this.render();
  }

  disconnectedCallback() {
    cleanupPopover(this.panel);
  }

  attributeChangedCallback() {
    if (this.button) this.render();
  }

  get value() {
    return this.#value;
  }

  set value(value) {
    this.#value = value;
    if (this.button) this.render();
  }

  get options() {
    return [...this.querySelectorAll(":scope > option")];
  }

  icon() {
    const icon = Object.assign(document.createElement("ui-icon"), { className: "icon-sm" });
    icon.setAttribute("name", this.getAttribute("icon"));
    return icon;
  }

  render() {
    const multiple = this.hasAttribute("multiple");
    const values = Array.isArray(this.#value) ? this.#value : [];
    const selected = (option) => multiple ? values.includes(option.value) : option.value === String(this.#value);
    const current = this.options.find(selected);
    const summary = multiple ? this.options.filter(selected).map((option) => option.textContent).join(" · ") : current ? current.textContent : "";
    this.label.textContent = summary || this.getAttribute("placeholder") || "";
    this.button.title = summary || "";
    if (current && this.hasAttribute("icon")) this.label.prepend(this.icon());
    this.label.classList.toggle("text-subtle", !current);
    this.button.disabled = this.hasAttribute("disabled");
    this.panel.replaceChildren(...this.options.map((option) => {
      const item = Object.assign(document.createElement("button"), { type: "button", className: "dropdown-option" });
      if (option.title) item.title = option.title;
      if (this.hasAttribute("icon")) item.append(this.icon());
      if (multiple) {
        const check = Object.assign(document.createElement("ui-icon"), { className: "icon-sm dropdown-check" });
        check.setAttribute("name", "check");
        item.append(check);
      }
      item.append(Object.assign(document.createElement("span"), { className: "dropdown-option-label", textContent: option.textContent }));
      if (option.dataset.meta) {
        item.append(Object.assign(document.createElement("span"), { className: "dropdown-option-meta", textContent: option.dataset.meta }));
      }
      item.setAttribute("aria-selected", selected(option));
      item.addEventListener("click", () => {
        if (multiple) {
          const next = values.includes(option.value) ? values.filter((value) => value !== option.value) : this.options.map((item) => item.value).filter((value) => value === option.value || values.includes(value));
          if (!next.length) return;
          this.#value = next;
        } else {
          this.#value = option.value;
          this.panel.hidePopover();
        }
        this.render();
        const detail = this.#value;
        this.dispatchEvent(new CustomEvent("input", { detail, bubbles: true }));
        this.dispatchEvent(new CustomEvent("change", { detail, bubbles: true }));
      });
      return item;
    }));
  }
});

/**
 * 分页：<ui-pager :page="page" :size="size" :total="total" @change="...">，
 * 居中显示总条数、当前页 / 总页数与每页数量，change 事件 detail 为 { page, size }。
 */
customElements.define("ui-pager", class extends HTMLElement {
  static observedAttributes = ["page", "size", "total", "sizes"];

  attributeChangedCallback() {
    const page = Number(this.getAttribute("page"));
    const size = Number(this.getAttribute("size"));
    const total = Number(this.getAttribute("total"));
    const pages = Math.max(1, Math.ceil(total / size));
    const sizes = (this.getAttribute("sizes") || "10,20,50,100").split(",");
    this.innerHTML = `
      <span>共 ${fmtNumber(total)} 条</span>
      <button type="button" class="btn btn-ghost btn-xs btn-square" data-page="${page - 1}" ${page <= 1 ? "disabled" : ""} aria-label="上一页"><ui-icon name="chevron-left" class="icon-sm"></ui-icon></button>
      <span class="num">${page} / ${pages}</span>
      <button type="button" class="btn btn-ghost btn-xs btn-square" data-page="${page + 1}" ${page >= pages ? "disabled" : ""} aria-label="下一页"><ui-icon name="chevron-right" class="icon-sm"></ui-icon></button>
      <ui-select variant="ghost">${sizes.map((item) => `<option value="${item}">${item} 条/页</option>`).join("")}</ui-select>`;
    const select = this.querySelector("ui-select");
    select.value = String(size);
    select.addEventListener("change", (event) => {
      event.stopPropagation();
      this.emit(1, Number(event.detail));
    });
    this.querySelectorAll("[data-page]").forEach((button) => button.addEventListener("click", () => this.emit(Number(button.dataset.page), size)));
  }

  emit(page, size) {
    this.dispatchEvent(new CustomEvent("change", { detail: { page, size } }));
  }
});

/**
 * 日期选择：原生实现的日历浮层，周一开始。mode="range" 时 x-model 值为 [开始, 结束]，否则为单个日期（YYYY-MM-DD）；未选择时为空。
 */
customElements.define("ui-date", class extends HTMLElement {
  #value = "";

  connectedCallback() {
    if (this.button) return;
    this.range = this.getAttribute("mode") === "range";
    this.button = Object.assign(document.createElement("button"), { type: "button" });
    this.panel = Object.assign(document.createElement("div"), { className: "dropdown-popover date-panel" });
    bindPopover(this.panel, this.button, this, 320);
    this.append(this.button, this.panel);
    this.button.addEventListener("click", (event) => event.target.closest("[data-clear]") ? this.pick(this.range ? [] : "") : this.panel.togglePopover() && anchor(this.button, this.panel, 320));
    this.panel.addEventListener("beforetoggle", (event) => {
      if (event.newState !== "open") return;
      const first = [this.#value].flat()[0];
      this.month = (first ? dayjs(first) : dayjs()).startOf("month");
      this.start = "";
      this.renderPanel();
    });
    this.panel.addEventListener("click", (event) => {
      const step = event.target.closest("[data-step]");
      const day = event.target.closest("[data-day]")?.dataset.day;
      if (step) {
        this.month = this.month.add(Number(step.dataset.step), "month");
        this.renderPanel();
      } else if (day && this.range && !this.start) {
        this.start = this.hover = day;
        this.renderPanel();
      } else if (day) {
        this.pick(this.range ? [this.start, day].sort() : day);
      }
    });
    this.panel.addEventListener("mouseover", (event) => {
      const day = event.target.closest("[data-day]")?.dataset.day;
      if (!this.start || !day || day === this.hover) return;
      this.hover = day;
      this.renderPanel();
    });
    this.render();
  }

  disconnectedCallback() {
    cleanupPopover(this.panel);
  }

  get value() {
    return this.#value;
  }

  set value(value) {
    this.#value = value;
    if (this.button) this.render();
  }

  pick(value) {
    this.#value = value;
    this.render();
    this.panel.hidePopover();
    this.dispatchEvent(new CustomEvent("input", { detail: value, bubbles: true }));
  }

  render() {
    const text = [this.#value].flat().join(" 至 ");
    this.button.innerHTML = `<ui-icon name="calendar-days" class="icon-sm text-subtle"></ui-icon><span class="grow truncate${text ? "" : " text-subtle"}">${text || this.getAttribute("placeholder")}</span>${text ? `<span class="date-clear" data-clear role="button" aria-label="清除日期"><ui-icon name="x" class="icon-sm"></ui-icon></span>` : ""}`;
  }

  renderPanel() {
    const picked = [this.#value].flat();
    const [from, to] = this.start ? [this.start, this.hover].sort() : [picked[0], picked.at(-1)];
    const today = dayjs().format("YYYY-MM-DD");
    const begin = this.month.subtract((this.month.day() + 6) % 7, "day");
    const days = Array.from({ length: 42 }, (_, index) => begin.add(index, "day")).map((day) => {
      const key = day.format("YYYY-MM-DD");
      const classes = [day.month() !== this.month.month() && "outside", key === today && "today", from && key >= from && key <= to && "in-range", (key === from || key === to) && "edge"].filter(Boolean).join(" ");
      return `<button type="button" class="date-day ${classes}" data-day="${key}">${day.date()}</button>`;
    });
    this.panel.innerHTML = `
      <div class="date-head">
        <button type="button" class="btn btn-ghost btn-xs btn-square" data-step="-1" aria-label="上个月"><ui-icon name="chevron-left" class="icon-sm"></ui-icon></button>
        <span class="num">${this.month.format("YYYY 年 M 月")}</span>
        <button type="button" class="btn btn-ghost btn-xs btn-square" data-step="1" aria-label="下个月"><ui-icon name="chevron-right" class="icon-sm"></ui-icon></button>
      </div>
      <div class="date-grid">${["一", "二", "三", "四", "五", "六", "日"].map((name) => `<span class="date-week">${name}</span>`).join("")}${days.join("")}</div>`;
  }
});

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

/* ---------- 页面：login ---------- */
Alpine.data("login", () => ({
  key: "",
  visible: false,
  loading: false,
  error: "",

  async submit() {
    this.loading = true;
    try {
      const data = await api("/auth/login", { method: "POST", body: {}, key: this.key });
      session.set({ key: this.key, role: data.role, name: data.name });
      this.$go("/");
    } catch (error) {
      this.error = error.message;
    } finally {
      this.loading = false;
    }
  },
}));

/* ---------- 页面：overview ---------- */
Alpine.data("overview", () => {
  let chart;
  const timers = {};

  return {
    period: "24h",
    calls: null,
    system: null,
    callsError: "",
    systemError: "",
    loading: false,
    modelPage: 1,
    modelSize: 8,

    init() {
      this.poll("calls", 30000);
      this.poll("system", 5000);
      this.$watch("period", () => {
        chart?.destroy();
        chart = undefined;
        this.calls = null;
        this.modelPage = 1;
        this.load("calls");
      });
      this.$watch("$store.theme.resolved", () => {
        if (this.calls?.summary?.total) this.drawChart();
      });
    },

    destroy() {
      Object.values(timers).forEach(clearTimeout);
      chart?.destroy();
    },

    poll(kind, interval) {
      const tick = async () => {
        if (!document.hidden) await this.load(kind);
        timers[kind] = setTimeout(tick, interval);
      };
      tick();
    },

    async load(kind) {
      try {
        this[kind] = await api(kind === "calls" ? `/api/overview/calls?period=${this.period}` : "/api/overview/system");
        this[`${kind}Error`] = "";
        if (kind === "calls") this.drawChart();
      } catch (error) {
        this[`${kind}Error`] = error.message;
      }
    },

    async refresh() {
      this.loading = true;
      await Promise.all([this.load("calls"), this.load("system")]);
      this.loading = false;
    },

    rate: (value) => value === null ? "—" : `${value.toFixed(1)}%`,

    get metrics() {
      const { summary } = this.calls;
      return [
        { label: "调用量", icon: "activity", value: fmtNumber(summary.total), meta: `成功 ${fmtNumber(summary.success)} · 失败 ${fmtNumber(summary.failed)}` },
        { label: "成功率", icon: "circle-check", value: this.rate(summary.success_rate), meta: `已完成 ${fmtNumber(summary.success + summary.failed)}` },
        { label: "进行中", icon: "loader-circle", value: fmtNumber(summary.running), meta: "尚未完成的调用" },
        { label: "平均耗时", icon: "clock-3", value: summary.average_duration_ms === null ? "—" : `${(summary.average_duration_ms / 1000).toFixed(1)} s`, meta: "已完成调用" },
      ];
    },

    get pagedModels() {
      return this.calls.models.slice((this.modelPage - 1) * this.modelSize, this.modelPage * this.modelSize);
    },

    get resources() {
      const { memory, disk } = this.system ?? {};
      return [
        { label: "本进程内存", icon: "memory-stick", tip: memory ? `本服务进程占用内存占系统总内存的比例；系统可用 ${fmtBytes(memory.available)}` : "本服务进程占用内存占系统总内存的比例", percent: memory?.process_percent, meta: memory ? `${fmtBytes(memory.process)} · 系统整体 ${memory.percent.toFixed(1)}%（${fmtBytes(memory.used)} / ${fmtBytes(memory.total)}）` : "—" },
        { label: "磁盘", icon: "hard-drive", tip: disk ? `运行目录所在磁盘：${disk.path}` : "运行目录所在磁盘", percent: disk?.percent, meta: disk ? `${fmtBytes(disk.used)} / ${fmtBytes(disk.total)} · 剩余 ${fmtBytes(disk.free)}` : "—" },
      ];
    },

    async drawChart() {
      const { default: Chart } = await import("chart.js/auto");
      await this.$nextTick();
      if (!this.$refs.trend) return;
      const style = getComputedStyle(document.documentElement);
      const token = (name) => style.getPropertyValue(name).trim();
      const textMuted = token("--color-text-muted");
      const gridColor = token("--chart-grid");
      const labels = this.calls.trend.map((item) => dayjs(item.time).format(this.period === "24h" ? "HH:mm" : "MM-DD HH:mm"));
      const datasets = [["success", "成功", "--chart-1"], ["failed", "失败", "--chart-2"], ["running", "进行中", "--chart-3"]].map(([key, label, color]) => ({
        label,
        data: this.calls.trend.map((item) => item[key]),
        backgroundColor: token(color),
        borderRadius: 4,
        maxBarThickness: 20,
        stack: "calls",
      }));
      Chart.defaults.font.family = token("--font-sans");
      Chart.defaults.font.size = 12;
      Chart.defaults.color = textMuted;
      if (chart) {
        Object.assign(chart.data, { labels, datasets });
        chart.options.color = textMuted;
        chart.options.plugins.legend.labels.color = textMuted;
        chart.options.scales.x.ticks.color = textMuted;
        chart.options.scales.y.ticks.color = textMuted;
        chart.options.scales.y.grid.color = gridColor;
        chart.update("none");
        return;
      }
      chart = new Chart(this.$refs.trend, {
        type: "bar",
        data: { labels, datasets },
        options: {
          maintainAspectRatio: false,
          animation: false,
          color: textMuted,
          interaction: { mode: "index", intersect: false },
          plugins: { legend: { position: "bottom", labels: { color: textMuted, boxWidth: 8, boxHeight: 8, usePointStyle: true, pointStyle: "rectRounded" } } },
          scales: {
            x: { stacked: true, grid: { display: false }, border: { display: false }, ticks: { color: textMuted, maxTicksLimit: 8, maxRotation: 0 } },
            y: { stacked: true, beginAtZero: true, border: { display: false }, grid: { color: gridColor }, ticks: { color: textMuted, precision: 0 } },
          },
        },
      });
    },
  };
});

/* ---------- 页面：chat ---------- */
const progressLabels = { getting_account: "确认可用账号", uploading: "上传图片", bootstrapping: "预热首页", getting_token: "获取凭证", preparing_conversation: "准备会话", starting_generation: "启动生成", generating: "生成中", receiving_image: "接收图片" };
const ratios = [["1:1", 1024, 1024, "square"], ["2:3", 1024, 1536, "rectangle-vertical"], ["3:2", 1536, 1024, "rectangle-horizontal"], ["3:4", 1024, 1365, "rectangle-vertical"], ["4:3", 1365, 1024, "rectangle-horizontal"], ["9:16", 1088, 1920, "rectangle-vertical"], ["16:9", 1920, 1088, "rectangle-horizontal"], ["auto", 1024, 1024, "image"]];
const running = (part) => part.status === "queued" || part.status === "running";
const imagePart = (task, index, total, ratio) => ({ type: "image_task", task_id: String(task.id), index, total, ratio, status: task.status, progress: task.progress, elapsed_seconds: task.elapsed_seconds, duration_ms: task.duration_ms, url: task.results[0]?.url, error: task.error });
const userContent = (text, images) => images.length ? [...(text ? [{ type: "text", text }] : []), ...images.map((image) => ({ type: "image_url", image_url: { url: image.url } }))] : text;
const sizeOf = (settings) => settings.ratio === "auto" ? "auto" : ratios.find(([value]) => value === settings.ratio).slice(1, 3).join("x");

/** 创作模式：每个模式对应的记录类型，第一个为默认类型。 */
const creationModes = [
  { value: "chat", label: "聊天", icon: "message-circle", types: ["chat"] },
  { value: "image", label: "生图", icon: "image", types: ["image"] },
  { value: "voice", label: "语音", icon: "audio-lines", types: ["speech", "transcription"] },
];
const recordIcons = { chat: "message-circle", image: "image", speech: "audio-lines", transcription: "mic" };

Alpine.data("chat", () => {
  const retrying = new Set();
  const pendingPreviews = new Map();
  let followed, recorder, selectionSeq = 0, pendingOps = 0;

  return {
    modes: creationModes,
    recordIcons,
    efforts: [["", "默认思考"], ["low", "低思考"], ["medium", "中思考"], ["high", "高思考"], ["xhigh", "超高思考"]],
    voices: [
      ["juniper", "Juniper · 开朗轻快"],
      ["maple", "Maple · 欢快直率"],
      ["cove", "Cove · 沉稳直接"],
      ["breeze", "Breeze · 生动真诚"],
      ["orbit", "Spruce · 平静笃定"],
      ["glimmer", "Sol · 机敏松弛"],
      ["ember", "Ember · 自信乐观"],
      ["fathom", "Arbor · 随和百搭"],
      ["vale", "Vale · 明亮好奇"],
    ],
    formats: [["mp3", "MP3"], ["opus", "Opus"], ["aac", "AAC"], ["flac", "FLAC"], ["wav", "WAV"]],
    ratios,
    progressLabels,
    mode: "chat",
    type: "chat",
    list: [],
    loaded: {},
    activeId: null,
    models: ["auto"],
    model: "auto",
    imageModels: [],
    effort: "",
    webSearch: false,
    voice: "cove",
    format: "mp3",
    audio: null,
    recording: false,
    quota: null,
    todayImages: null,
    dailyLimit: 0,
    settings: { ratio: "1:1", count: 1 },
    input: "",
    images: [],
    uploading: 0,
    previews: {},
    missingImages: {},
    loading: false,
    busyMap: {},
    error: "",
    sideOpen: false,
    gone: false,
    polling: new Set(),

    init() {
      api("/v1/models").then((result) => {
        const ids = [...new Set(result.data.map((item) => item.id))];
        this.models = [...new Set(["auto", ...result.data.filter((item) => item.type !== "image").map((item) => item.id)])];
        this.imageModels = result.data.filter((item) => item.type === "image").map((item) => item.id);
      }).catch((error) => this.error = error.message);
      api("/api/conversations").then((result) => this.list = result).catch((error) => this.error = error.message);
      this.loadQuota();
    },

    destroy() {
      this.gone = true;
      recorder?.stream.getTracks().forEach((track) => track.stop());
      Object.values(this.previews).forEach((url) => URL.revokeObjectURL(url));
    },

    get quotaLabel() {
      if (this.todayImages === null) return "今日生图 —";
      if (this.dailyLimit > 0 && this.quota !== null) return `今日 ${fmtNumber(this.todayImages)} · 剩 ${fmtNumber(this.quota)}`;
      return `今日生图 ${fmtNumber(this.todayImages)}`;
    },

    async loadQuota() {
      if (session.get().role !== "admin") return;
      try {
        const s = await api("/api/accounts/summary");
        this.quota = s.quota;
        this.todayImages = s.today_images ?? 0;
        this.dailyLimit = s.daily_limit ?? 0;
      } catch (error) {
        toast(error.message);
      }
    },

    get active() {
      return this.loaded[this.activeId];
    },

    get messages() {
      return this.active ? this.active.messages : [];
    },

    beginOp() {
      pendingOps++;
      this.loading = true;
    },

    endOp() {
      pendingOps = Math.max(0, pendingOps - 1);
      this.loading = pendingOps > 0;
    },

    markBusy(id, delta) {
      if (id == null) return;
      const next = (this.busyMap[id] || 0) + delta;
      if (next > 0) {
        this.busyMap = { ...this.busyMap, [id]: next };
      } else {
        const { [id]: _, ...rest } = this.busyMap;
        this.busyMap = rest;
      }
    },

    isBusy(id) {
      return id != null && (Boolean(this.busyMap[id]) || this.polling.has(id));
    },

    get hasBusy() {
      return this.loading || Object.keys(this.busyMap).length > 0 || this.polling.size > 0;
    },

    get waiting() {
      const busy = this.activeId != null ? this.isBusy(this.activeId) : this.loading;
      return busy && this.messages.at(-1)?.role === "user";
    },

    get canSend() {
      if (this.loading || this.uploading > 0) return false;
      if (this.mode === "chat") return this.input || this.images.length;
      if (this.type === "transcription") return Boolean(this.audio);
      return this.input;
    },

    get placeholder() {
      return { chat: this.webSearch ? "搜索网络并提问" : "输入问题", image: this.images.length ? "描述如何修改参考图" : "描述想要生成的画面", speech: "输入要合成的文本" }[this.type];
    },

    get settingsLabel() {
      return `${this.settings.ratio} · ${this.settings.count} 张`;
    },

    setMode(mode) {
      this.mode = mode;
      this.setType(creationModes.find((item) => item.value === mode).types[0]);
    },

    setType(type) {
      this.type = type;
      this.model = type === "image" ? this.imageModels[0] : "auto";
      this.webSearch = false;
      this.error = "";
      if (this.mode === "voice") this.images = [];
    },

    async select(id) {
      const seq = ++selectionSeq;
      try {
        const conversation = await api(`/api/conversations/${id}`);
        if (this.gone || seq !== selectionSeq || !this.list.some((entry) => entry.id === id)) return;
        this.loaded[id] = conversation;
        this.activeId = id;
        this.error = "";
        this.sideOpen = false;
        this.poll(id);
      } catch (error) {
        if (seq !== selectionSeq) return;
        this.error = error.message;
      }
    },

    newRecord() {
      selectionSeq++;
      this.activeId = null;
      this.error = "";
      this.sideOpen = false;
    },

    async remove(item) {
      if (this.isBusy(item.id)) {
        toast("该记录正在生成中，请稍后再删除", "warning");
        return;
      }
      if (!await confirmDialog({ title: "删除记录", text: `确定删除「${item.title}」吗？`, ok: "删除" })) return;
      if (this.isBusy(item.id)) {
        toast("该记录正在生成中，请稍后再删除", "warning");
        return;
      }
      try {
        await api(`/api/conversations/${item.id}`, { method: "DELETE" });
        this.list = this.list.filter((entry) => entry.id !== item.id);
        delete this.loaded[item.id];
        if (this.activeId === item.id) {
          selectionSeq++;
          this.activeId = null;
        }
      } catch (error) {
        toast(error.message);
      }
    },

    async clearAll() {
      if (this.hasBusy) {
        toast("当前有正在进行的生成任务，请等待完成后再清空", "warning");
        return;
      }
      if (!await confirmDialog({ title: "清空记录", text: "删除全部创作记录，此操作无法撤销。", ok: "全部删除" })) return;
      if (this.hasBusy) return;
      try {
        await api("/api/conversations", { method: "DELETE" });
        selectionSeq++;
        this.list = [];
        this.loaded = {};
        this.activeId = null;
        this.sideOpen = false;
      } catch (error) {
        toast(error.message);
      }
    },

    /** 更新本地记录并同步保存。 */
    async save(id, changes) {
      if (!this.loaded[id]) return;
      Object.assign(this.loaded[id], changes);
      await api(`/api/conversations/${id}`, { method: "PATCH", body: changes });
    },

    /** 有当前记录就一直追加一轮，只有用户点「新建」后（无当前记录）的第一次提交才创建记录；turn 只含本轮用户消息，不带上下文。 */
    async begin(type, model, title, content, extra) {
      const turn = [{ role: "user", content }];
      if (this.active) {
        const messages = [...this.active.messages, ...turn];
        await this.save(this.activeId, { messages });
        return { id: this.activeId, messages, turn };
      }
      const created = await api("/api/conversations", { method: "POST", body: { title: title.slice(0, 30), type, model, messages: turn, extra } });
      selectionSeq++;
      this.loaded[created.id] = created;
      this.list.unshift({ id: created.id, title: created.title, type });
      this.activeId = created.id;
      return { id: created.id, messages: turn, turn };
    },

    rememberPreview(url, blob) {
      if (!isUploadUrl(url)) return url;
      if (this.previews[url]) return this.previews[url];
      const objectUrl = URL.createObjectURL(blob);
      this.previews[url] = objectUrl;
      delete this.missingImages[url];
      return objectUrl;
    },

    loadPreview(url) {
      if (!isUploadUrl(url)) return Promise.resolve(url);
      if (this.previews[url]) return Promise.resolve(this.previews[url]);
      if (this.missingImages[url]) return Promise.resolve("");
      if (pendingPreviews.has(url)) return pendingPreviews.get(url);
      const task = api.blob(url)
        .then((blob) => this.gone ? "" : this.rememberPreview(url, blob))
        .catch(() => {
          if (!this.gone) this.missingImages[url] = true;
          return "";
        })
        .finally(() => pendingPreviews.delete(url));
      pendingPreviews.set(url, task);
      return task;
    },

    imageSrc(url) {
      if (!url) return "";
      if (!isUploadUrl(url)) return url;
      if (this.previews[url]) return this.previews[url];
      if (!this.missingImages[url]) this.loadPreview(url);
      return "";
    },

    imageMissing(url) {
      return Boolean(url && this.missingImages[url]);
    },

    markImageMissing(url) {
      if (url) this.missingImages[url] = true;
    },

    async normalizeReference(url, name) {
      const filename = name || "image.png";
      if (!url) throw new Error("参考图地址为空");
      if (url.startsWith("data:")) {
        const file = await urlToFile(url, filename);
        const uploaded = await uploadImage(file);
        this.rememberPreview(uploaded.url, file);
        return { id: uid(), name: filename, url: uploaded.url };
      }
      if (isUploadUrl(url)) {
        const preview = await this.loadPreview(url);
        if (!preview) throw new Error("参考图已过期或不存在");
        return { id: uid(), name: filename, url };
      }
      return { id: uid(), name: filename, url };
    },

    async addImages(files) {
      const picked = [...files];
      if (!picked.length) return;
      this.error = "";
      this.uploading++;
      try {
        const images = await Promise.all(picked.map(async (file) => {
          const filename = file.name || "image.png";
          if (!file.type.startsWith("image/")) throw new Error(`${filename} 不是图片文件`);
          if (file.size > 10 * 1024 * 1024) throw new Error(`${filename} 超过 10MB`);
          const uploaded = await uploadImage(file);
          this.rememberPreview(uploaded.url, file);
          return { id: uid(), name: filename, url: uploaded.url };
        }));
        this.images.push(...images);
      } catch (error) {
        this.error = error.message;
      } finally {
        this.uploading--;
      }
    },

    paste(event) {
      if (this.mode === "voice" || !event.clipboardData.files.length) return;
      event.preventDefault();
      this.addImages(event.clipboardData.files);
    },

    send() {
      if (!this.canSend) return;
      if (this.mode === "image") return this.runImageTurn(this.input, this.model, this.settings, this.images);
      if (this.type === "speech") return this.sendSpeech();
      if (this.type === "transcription") return this.sendTranscription();
      return this.sendChat();
    },

    async sendChat() {
      const extra = { web_search: this.webSearch, reasoning_effort: this.effort };
      const body = { model: this.model, stream: true, ...(this.effort && { reasoning: { effort: this.effort } }), ...(this.webSearch && { tools: [{ type: "web_search" }] }) };
      let busyId = this.active ? this.activeId : null;
      this.beginOp();
      this.markBusy(busyId, 1);
      this.error = "";
      let id, base, turn, output = "";
      try {
        ({ id, messages: base, turn } = await this.begin("chat", this.model, this.input || "图片提问", userContent(this.input, this.images), extra));
        if (busyId == null) {
          busyId = id;
          this.markBusy(busyId, 1);
        }
        this.input = "";
        this.images = [];
        await api.stream("/v1/responses", { ...body, input: turn }, (event) => {
          if (event.type !== "response.output_text.delta") return;
          output += event.delta;
          if (this.loaded[id]) this.loaded[id].messages = [...base, { role: "assistant", content: output }];
        });
        await this.save(id, { messages: [...base, { role: "assistant", content: output }] });
      } catch (error) {
        this.error = error.message;
        if (id && !output) await this.save(id, { messages: [...base, { role: "assistant", content: error.message }] }).catch(() => {});
      } finally {
        this.markBusy(busyId, -1);
        this.endOp();
      }
    },

    async sendSpeech() {
      const { input, voice, format } = this;
      let busyId = this.active ? this.activeId : null;
      this.beginOp();
      this.markBusy(busyId, 1);
      this.error = "";
      let id, base;
      try {
        ({ id, messages: base } = await this.begin("speech", voice, input, input, { voice, format }));
        if (busyId == null) {
          busyId = id;
          this.markBusy(busyId, 1);
        }
        this.input = "";
        const blob = await api.blob("/v1/audio/speech", { method: "POST", body: { input, voice, response_format: format } });
        await this.save(id, { messages: [...base, { role: "assistant", content: [{ type: "audio", url: await readDataUrl(blob), format }] }] });
      } catch (error) {
        this.error = error.message;
        if (id) await this.save(id, { messages: [...base, { role: "assistant", content: `合成失败：${error.message}` }] }).catch(() => {});
      } finally {
        this.markBusy(busyId, -1);
        this.endOp();
      }
    },

    async sendTranscription() {
      const file = this.audio;
      const form = new FormData();
      form.append("file", file);
      form.append("model", "gpt-transcribe");
      let busyId = this.active ? this.activeId : null;
      this.beginOp();
      this.markBusy(busyId, 1);
      this.error = "";
      let id, base;
      try {
        ({ id, messages: base } = await this.begin("transcription", "gpt-transcribe", file.name, [{ type: "audio_file", name: file.name, size: file.size }], {}));
        if (busyId == null) {
          busyId = id;
          this.markBusy(busyId, 1);
        }
        this.audio = null;
        const { text } = await api("/v1/audio/transcriptions", { method: "POST", body: form });
        await this.save(id, { messages: [...base, { role: "assistant", content: text }] });
      } catch (error) {
        this.error = error.message;
        if (id) await this.save(id, { messages: [...base, { role: "assistant", content: `转写失败：${error.message}` }] }).catch(() => {});
      } finally {
        this.markBusy(busyId, -1);
        this.endOp();
      }
    },

    pickAudio(event) {
      this.audio = event.target.files[0];
      this.error = "";
      event.target.value = "";
    },

    async startRecording() {
      this.error = "";
      try {
        const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
        const chunks = [];
        recorder = new MediaRecorder(stream);
        recorder.ondataavailable = (event) => chunks.push(event.data);
        recorder.onstop = () => {
          stream.getTracks().forEach((track) => track.stop());
          const blob = new Blob(chunks, { type: recorder.mimeType });
          this.audio = new File([blob], `录音-${dayjs().format("MMDD-HHmmss")}.webm`, { type: blob.type });
          this.recording = false;
        };
        recorder.start();
        this.recording = true;
      } catch (error) {
        this.error = error.message;
      }
    },

    stopRecording() {
      recorder.stop();
    },

    async submitImage(prompt, model, settings, refs, historyId, turnId) {
      if (!refs.length) return api("/api/tasks/image-generation", { method: "POST", body: { prompt, history_id: historyId, turn_id: turnId, model, size: sizeOf(settings), n: 1 } });
      return api("/api/tasks/image-edit", {
        method: "POST",
        body: {
          prompt,
          ...(historyId && { history_id: historyId }),
          ...(turnId && { turn_id: turnId }),
          model,
          size: sizeOf(settings),
          n: 1,
          images: refs.map((image) => ({ url: image.url, filename: image.name })),
        },
      });
    },

    async runImageTurn(prompt, model, settings, refs) {
      const turn = { prompt, model, settings: { ...settings }, references: refs.map(({ id, name, url }) => ({ id, name, url })) };
      const extra = { image_settings: turn.settings };
      let busyId = this.active ? this.activeId : null;
      this.beginOp();
      this.markBusy(busyId, 1);
      this.error = "";
      let id, base, parts = [];
      const assistant = (content) => ({ role: "assistant", content, image_turn: turn });
      try {
        ({ id, messages: base } = await this.begin("image", model, prompt, userContent(prompt, refs), extra));
        if (busyId == null) {
          busyId = id;
          this.markBusy(busyId, 1);
        }
        this.input = "";
        this.images = [];
        const first = await this.submitImage(prompt, model, settings, refs);
        const tasks = [first, ...await Promise.all(Array.from({ length: settings.count - 1 }, () => this.submitImage(prompt, model, settings, refs, first.history_id || first.id, first.turn_id || first.id)))];
        const ids = tasks.map((task) => String(task.id));
        parts = tasks.map((task, index) => imagePart(task, index + 1, tasks.length, settings.ratio));
        await this.save(id, { messages: [...base, assistant(parts)], extra: { ...extra, image_task_ids: ids } });
        await this.poll(id);
      } catch (error) {
        this.error = error.message;
        if (id) await this.save(id, { messages: [...base, assistant(parts.length ? parts.map((part) => running(part) ? { ...part, status: "error", error: error.message } : part) : `生成失败：${error.message}`)] }).catch(() => {});
      } finally {
        this.markBusy(busyId, -1);
        this.endOp();
      }
    },

    /** 轮询会话里未结束的生图任务直到全部结束；离开页面时停止，回到会话后由 select 接着轮询。 */
    async poll(id) {
      if (this.polling.has(id)) return;
      this.polling.add(id);
      this.markBusy(id, 1);
      try {
        while (!this.gone) {
          const current = this.loaded[id];
          if (!current) break;
          const ids = current.messages.flatMap((message) => this.parts(message, "image_task")).filter(running).map((part) => part.task_id);
          if (!ids.length) break;
          await sleep(2000);
          if (this.gone || !this.loaded[id]) break;
          const found = new Map((await api(`/api/tasks?ids=${ids}`)).items.map((task) => [String(task.id), task]));
          const latest = this.loaded[id];
          if (this.gone || !latest) break;
          const messages = latest.messages.map((message) => this.parts(message, "image_task").some((part) => found.has(part.task_id)) ? { ...message, content: message.content.map((part) => found.has(part.task_id) ? imagePart(found.get(part.task_id), part.index, part.total, part.ratio) : part) } : message);
          await this.save(id, { messages });
        }
        this.loadQuota();
      } catch (error) {
        this.error = error.message;
      } finally {
        this.polling.delete(id);
        this.markBusy(id, -1);
      }
    },

    async retryTask(messageIndex, failed, turn) {
      const id = this.activeId;
      if (id == null || !this.loaded[id] || retrying.has(failed.task_id)) return;
      retrying.add(failed.task_id);
      this.beginOp();
      this.markBusy(id, 1);
      this.error = "";
      const replace = (taskId, part) => {
        const record = this.loaded[id];
        if (!record) return Promise.resolve();
        return this.save(id, { messages: record.messages.map((message, index) => index === messageIndex ? { ...message, content: message.content.map((item) => item.task_id === taskId ? part : item) } : message) });
      };
      try {
        const previous = (await api(`/api/tasks?ids=${failed.task_id}`)).items[0];
        const refs = turn.references || [];
        let part = imagePart(await this.submitImage(turn.prompt, turn.model, turn.settings, refs, previous?.history_id || previous?.id, previous?.turn_id || previous?.id), failed.index, failed.total, failed.ratio);
        await replace(failed.task_id, part);
        while (running(part) && !this.gone && this.loaded[id]) {
          await sleep(2000);
          if (this.gone || !this.loaded[id]) break;
          const task = (await api(`/api/tasks?ids=${part.task_id}`)).items[0];
          if (!task) break;
          const next = imagePart(task, failed.index, failed.total, failed.ratio);
          await replace(part.task_id, next);
          part = next;
        }
        this.loadQuota();
      } catch (error) {
        this.error = error.message;
      } finally {
        retrying.delete(failed.task_id);
        this.markBusy(id, -1);
        this.endOp();
      }
    },

    /** 把图片记录的提示词、参考图和设置放回输入框。 */
    async reuseTurn(turn) {
      this.error = "";
      this.setMode("image");
      this.input = turn.prompt;
      this.model = turn.model;
      this.settings = { ...turn.settings };
      const refs = turn.references || [];
      if (!refs.length) {
        this.images = [];
        return;
      }
      this.uploading++;
      try {
        const results = await Promise.allSettled(refs.map((ref) => this.normalizeReference(ref.url, ref.name)));
        this.images = results.filter((item) => item.status === "fulfilled").map((item) => item.value);
        const failed = results.filter((item) => item.status === "rejected");
        if (failed.length) {
          this.error = failed.length === refs.length ? failed[0].reason.message : "部分参考图已过期或无法读取，已跳过";
        }
      } finally {
        this.uploading--;
      }
    },

    async addToEdit(url, name, turn) {
      this.error = "";
      if (this.mode === "voice" || turn) this.setMode("image");
      if (turn) {
        this.model = turn.model;
        this.settings = { ...turn.settings };
      }
      this.uploading++;
      try {
        this.images.push(await this.normalizeReference(url, name));
      } catch (error) {
        this.error = error.message;
      } finally {
        this.uploading--;
      }
    },

    openMessageImages(message, imageIndex) {
      const parts = this.parts(message, "image_url");
      const target = parts[imageIndex]?.image_url?.url;
      const items = parts
        .map((item) => item.image_url?.url)
        .filter((url) => url && !this.imageMissing(url))
        .map((url) => ({ url, src: this.imageSrc(url) }))
        .filter((item) => item.src);
      if (!items.length) return;
      const targetIndex = Math.max(0, items.findIndex((item) => item.url === target));
      lightbox(items.map(({ src }) => ({ src })), targetIndex);
    },

    setRatio(ratio) {
      this.settings.ratio = ratio;
    },

    text: (message) => typeof message.content === "string" ? message.content : message.content.filter((part) => part.type === "text").map((part) => part.text).join(""),
    parts: (message, type) => Array.isArray(message.content) ? message.content.filter((part) => part.type === type) : [],

    openImage(message, part) {
      const done = this.parts(message, "image_task").filter((item) => item.url);
      const prompt = message.image_turn?.prompt || "";
      lightbox(done.map((item) => ({ src: item.url, prompt })), done.indexOf(part));
    },

    turnMeta(turn) {
      const { ratio, count } = turn.settings;
      return `${turn.model} · ${ratio} · ${count} 张`;
    },

    taskMeta(part) {
      if (part.status === "success") return `${(part.duration_ms / 1000).toFixed(1)}s`;
      if (part.status === "running") return `${part.elapsed_seconds.toFixed(1)}s`;
      return part.status === "error" ? "生成失败" : "等待中";
    },

    lightbox,

    /** 停留在底部时跟随新内容滚动，切换记录后直接定位到底部。 */
    follow(el) {
      const changed = this.activeId !== followed;
      followed = this.activeId;
      if (!this.messages.length) return;
      if (changed || el.scrollHeight - el.scrollTop - el.clientHeight < 120) this.$nextTick(() => el.scrollTop = el.scrollHeight);
    },
  };
});

/* ---------- 页面：accounts ---------- */
/** 远程来源：key 为列表字段，items 为远程账号路径与字段，body 为导入时的请求字段。 */
const SOURCES = {
  cpa: { key: "pools", path: "/api/cpa/pools", items: "files", body: "names" },
  sub2api: { key: "servers", path: "/api/sub2api/servers", items: "accounts", body: "account_ids" },
};

const JOB_STATUS = { pending: ["排队中", "badge-info"], running: ["导入中", "badge-info"], completed: ["已完成", "badge-success"], failed: ["失败", "badge-error"] };

const importText = (data) => `新增 ${data.added} 个，跳过 ${data.skipped} 个${data.errors.length ? `，失败 ${data.errors.length} 个：${data.errors[0].error}` : ""}`;

const accountOf = (raw) => raw.access_token || raw.accessToken ? { ...raw, access_token: raw.access_token || raw.accessToken, accessToken: undefined } : null;

const isAccountNotFoundError = (error) => error?.status === 404 || /账号不存在/.test(error?.message || "");

Alpine.data("accounts", () => {
  const timers = {};
  let loadSeq = 0;
  let gone = false;
  let lastLoadedAt = 0;
  let lastAutoRefreshAt = 0;
  let onVisibilityChange = null;
  let onWindowFocus = null;
  let actionMenuEl = null;
  let actionMenuTrigger = null;
  let onActionMenuViewportChange = null;
  let skipActionMenuToggleKey = "";
  let skipActionMenuToggleAt = 0;

  return {
    tab: "accounts",
    statuses: { 正常: "badge-success", 限流: "badge-warning", 生图冷却: "badge-warning", 上传冷却: "badge-warning", 达日上限: "badge-warning", 异常: "badge-error", 禁用: "badge-neutral" },
    filterStatuses: ["正常", "限流", "生图冷却", "上传冷却", "达日上限", "异常", "禁用"],
    editStatuses: ["正常", "异常", "禁用"],
    jobStatus: JOB_STATUS,

    summary: null,
    items: [],
    types: [],
    total: 0,
    page: 1,
    size: 10,
    query: "",
    type: "",
    status: "",
    loading: true,
    selected: [],
    busy: "",
    models: { open: false, loading: false, items: [] },
    detail: null,
    detailTab: "info",
    actionMenuKey: "",
    actionMenuFallback: null,
    rowActionBusy: {},
    memoryStates: {},
    batch: { open: false, action: "", title: "", running: false, total: 0, done: 0, succeeded: 0, failed: 0, rows: [] },
    edit: { open: false, account: null, status: "", proxy: "", saving: false, testing: false },
    imp: { open: false, method: "menu", tokens: "", session: "", codex: "", email: "", oauth: null, callback: "", starting: false, submitting: false },

    pools: null,
    servers: null,
    syncing: "",
    poolForm: { open: false },
    serverForm: { open: false },
    browser: { open: false, kind: "cpa", source: null, rows: [], selected: [], query: "", page: 1, size: 50, starting: false },

    init() {
      this.loadAccounts();
      this.$watch("tab", (tab) => {
        this.closeActionMenu();
        tab === "accounts" ? this.loadAccounts() : this.loadSources(tab);
      });
      this.$watch("query", () => this.reload());
      this.$watch("type", () => this.reload());
      this.$watch("status", () => this.reload());

      onVisibilityChange = () => {
        if (document.hidden) return;
        this.triggerForegroundRefresh("visibility");
      };
      onWindowFocus = () => {
        this.triggerForegroundRefresh("focus");
      };
      onActionMenuViewportChange = (event) => {
        if (!actionMenuEl || !isPopoverOpen(actionMenuEl)) return;
        const scrollTarget = event?.type === "scroll" ? event.target : null;
        if (scrollTarget && (scrollTarget === actionMenuEl || (scrollTarget instanceof Node && actionMenuEl.contains(scrollTarget)))) return;
        if (!actionMenuTrigger || !actionMenuTrigger.isConnected) {
          this.closeActionMenu();
          return;
        }
        const rect = actionMenuTrigger.getBoundingClientRect();
        const clip = actionMenuTrigger.closest(".table-wrap") || actionMenuTrigger.closest(".main");
        const clipRect = clip ? clip.getBoundingClientRect() : null;
        const topBound = Math.max(0, clipRect ? clipRect.top : 0);
        const bottomBound = Math.min(innerHeight, clipRect ? clipRect.bottom : innerHeight);
        const leftBound = Math.max(0, clipRect ? clipRect.left : 0);
        const rightBound = Math.min(innerWidth, clipRect ? clipRect.right : innerWidth);
        const visible = (rect.width > 0 || rect.height > 0)
          && rect.bottom > topBound && rect.top < bottomBound
          && rect.right > leftBound && rect.left < rightBound;
        if (!visible) this.closeActionMenu();
        else this.positionActionMenu();
      };
      document.addEventListener("visibilitychange", onVisibilityChange);
      window.addEventListener("focus", onWindowFocus);
      document.addEventListener("scroll", onActionMenuViewportChange, true);
      window.addEventListener("resize", onActionMenuViewportChange);
    },

    destroy() {
      gone = true;
      this.closeActionMenu();
      Object.values(timers).forEach(clearTimeout);
      if (onVisibilityChange) {
        document.removeEventListener("visibilitychange", onVisibilityChange);
        onVisibilityChange = null;
      }
      if (onWindowFocus) {
        window.removeEventListener("focus", onWindowFocus);
        onWindowFocus = null;
      }
      if (onActionMenuViewportChange) {
        document.removeEventListener("scroll", onActionMenuViewportChange, true);
        window.removeEventListener("resize", onActionMenuViewportChange);
        onActionMenuViewportChange = null;
      }
      actionMenuEl = null;
    },

    canAutoRefresh() {
      return !gone
        && !document.hidden
        && this.tab === "accounts"
        && !this.loading
        && !this.busy
        && !this.hasRowActionBusy
        && !this.actionMenuKey
        && !this.batch.running
        && !this.edit.open
        && !this.edit.saving
        && !this.imp.open
        && !this.imp.submitting
        && !this.poolForm.open
        && !this.serverForm.open
        && !this.browser.open
        && !Alpine.store("confirm").open;
    },

    triggerForegroundRefresh(source) {
      if (!this.canAutoRefresh()) return;
      const now = Date.now();
      if (source === "focus") {
        if (now - lastAutoRefreshAt < 2000 || now - lastLoadedAt < 2000) return;
      } else if (now - lastAutoRefreshAt < 500) {
        return;
      }
      lastAutoRefreshAt = now;
      this.loadAccounts({ silent: true, keepSelection: true });
    },

    sameAccount(a, b) {
      if (!a || !b) return false;
      if (a.access_token && b.access_token && a.access_token === b.access_token) return true;
      if (a.email && b.email && a.email === b.email) return true;
      return false;
    },

    findAccount(items, target) {
      if (!Array.isArray(items) || !target) return null;
      return items.find((item) => this.sameAccount(item, target)) || null;
    },

    closeModalsForAccount(account) {
      if (!account) return;
      if (this.actionMenuAccount && this.sameAccount(this.actionMenuAccount, account)) {
        this.closeActionMenu();
      }
      if (this.detail && this.sameAccount(this.detail, account)) {
        this.detail = null;
      }
      if (this.edit.open && this.edit.account && this.sameAccount(this.edit.account, account)) {
        this.edit.open = false;
        this.edit.account = null;
      }
    },

    /* ---------- 账号 ---------- */
    async loadAccounts({ silent = false, keepSelection = false } = {}) {
      const seq = ++loadSeq;
      if (!silent) this.loading = true;
      const params = new URLSearchParams({ page: this.page, page_size: this.size, query: this.query, type: this.type, status: this.status });
      try {
        let [summary, data] = await Promise.all([api("/api/accounts/summary"), api(`/api/accounts?${params}`)]);
        if (gone || seq !== loadSeq) return;

        if (data.total === 0 && this.page > 1) {
          this.page = 1;
        } else if (this.page > 1 && data.items.length === 0 && data.total > 0) {
          this.page = Math.max(1, Math.ceil(data.total / this.size));
          const fallbackParams = new URLSearchParams({ page: this.page, page_size: this.size, query: this.query, type: this.type, status: this.status });
          data = await api(`/api/accounts?${fallbackParams}`);
          if (gone || seq !== loadSeq) return;
        }

        let nextSelected = [];
        if (keepSelection && this.selected.length) {
          const prevByToken = new Map(this.items.map((item) => [item.access_token, item]));
          const currentTokens = new Set(data.items.map((item) => item.access_token));
          const currentByEmail = new Map(data.items.filter((item) => item.email).map((item) => [item.email, item]));
          for (const token of this.selected) {
            if (currentTokens.has(token)) {
              if (!nextSelected.includes(token)) nextSelected.push(token);
            } else {
              const prev = prevByToken.get(token);
              const rotated = prev?.email ? currentByEmail.get(prev.email) : null;
              if (rotated && !nextSelected.includes(rotated.access_token)) {
                nextSelected.push(rotated.access_token);
              }
            }
          }
        }

        Object.assign(this, { summary, items: data.items, types: data.types, total: data.total, selected: nextSelected });
        lastLoadedAt = Date.now();

        if (this.batch.rows.length) {
          for (const row of this.batch.rows) {
            const matched = this.findAccount(data.items, row.account);
            if (matched) row.account = matched;
          }
        }

        const openTargets = [];
        if (this.detail) openTargets.push({ kind: "detail", account: this.detail });
        if (this.edit.open && this.edit.account) openTargets.push({ kind: "edit", account: this.edit.account });

        const missingTargets = [];
        for (const target of openTargets) {
          const matched = this.findAccount(data.items, target.account);
          if (matched) {
            if (target.kind === "detail") this.detail = matched;
            else if (this.edit.open) this.edit.account = matched;
          } else {
            missingTargets.push(target);
          }
        }

        if (missingTargets.length) {
          const noFilter = !this.query && !this.type && !this.status;
          const hasCompletePool = summary.total === 0 || (noFilter && data.items.length >= data.total);
          if (hasCompletePool) {
            for (const target of missingTargets) this.closeModalsForAccount(target.account);
          } else {
            const verifiedByEmail = new Map();
            for (const target of missingTargets) {
              const email = target.account?.email;
              if (!email) continue;
              if (!verifiedByEmail.has(email)) {
                try {
                  const lookupParams = new URLSearchParams({ page: 1, page_size: 20, query: email, type: "", status: "" });
                  const lookup = await api(`/api/accounts?${lookupParams}`);
                  if (gone || seq !== loadSeq) return;
                  verifiedByEmail.set(email, lookup);
                } catch {
                  verifiedByEmail.set(email, null);
                }
              }
              const lookup = verifiedByEmail.get(email);
              if (!lookup) continue;
              const matched = this.findAccount(lookup.items, target.account);
              if (matched) {
                if (target.kind === "detail" && this.detail && this.sameAccount(this.detail, target.account)) {
                  this.detail = matched;
                } else if (target.kind === "edit" && this.edit.open && this.edit.account && this.sameAccount(this.edit.account, target.account)) {
                  this.edit.account = matched;
                }
              } else if (lookup.total <= lookup.items.length) {
                this.closeModalsForAccount(target.account);
              }
            }
          }
        }
      } catch (error) {
        if (!gone && seq === loadSeq && !silent) toast(error.message);
      } finally {
        if (!gone && seq === loadSeq) this.loading = false;
      }
    },

    reload() {
      this.closeActionMenu();
      this.page = 1;
      this.loadAccounts();
    },

    get metrics() {
      const { total, active, limited, abnormal, disabled, inflight, today_images = 0, daily_limit = 0 } = this.summary;
      return [
        { label: "账号总数", icon: "users-round", value: total, meta: `禁用 ${disabled}` },
        { label: "可用账号", icon: "circle-check", value: active, meta: `冷却/受限 ${limited} · 异常 ${abnormal}` },
        { label: "今日生图", icon: "coins", value: today_images, meta: daily_limit > 0 ? `单号软上限 ${daily_limit} 张/日` : "不限张数 · 动态冷却" },
        { label: "进行中", icon: "activity", value: inflight, meta: "正在生成的图片" },
      ];
    },

    get abnormal() {
      return this.items.filter((item) => item.status === "异常");
    },

    get allSelected() {
      return this.items.length > 0 && this.selected.length === this.items.length;
    },

    resetText(value) {
      if (!value) return "—";
      const seconds = dayjs(value).diff(dayjs(), "second");
      if (seconds <= 0) return "已恢复";
      const pad = (number) => String(number).padStart(2, "0");
      return `${Math.floor(seconds / 3600)}h:${pad(Math.floor(seconds % 3600 / 60))}m`;
    },

    mask: (value) => `${value.slice(0, 28)}…${value.slice(-14)}`,

    async remove(tokens, title) {
      const targetTokens = [...tokens];
      if (!targetTokens.length) return;
      if (!await confirmDialog({ title, text: "删除后无法恢复。", ok: "删除" })) return;
      const targetAccounts = targetTokens.map((token) => this.items.find((item) => item.access_token === token) || { access_token: token });
      this.busy = "delete";
      try {
        await api("/api/accounts", { method: "DELETE", body: { tokens: targetTokens } });
        targetAccounts.forEach((account) => this.closeModalsForAccount(account));
      } catch (error) {
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true });
        } finally {
          this.busy = "";
        }
      }
    },

    async queryAll() {
      this.busy = "quota";
      try {
        const data = await api("/api/accounts/quota", { method: "POST" });
        if (data.errors?.length) {
          toast(`${data.queried} 个账号已更新，${data.errors.length} 个失败：${data.errors[0].error}`);
        } else {
          toast(data.queried ? `已刷新全部 ${data.queried} 个账号` : "没有可刷新的账号", data.queried ? "success" : "info");
        }
      } catch (error) {
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true });
        } finally {
          this.busy = "";
        }
      }
    },

    hasCooldown(account) {
      return Boolean(account && (account.image_cooldown_until || account.upload_cooldown_until));
    },

    dailyText(account) {
      if (!account) return "—";
      const used = Math.max(0, account.daily_image_count || 0);
      return account.daily_image_limit > 0 ? `${used} / ${account.daily_image_limit}` : `${used} 张`;
    },

    cooldownText(account) {
      if (!account) return "";
      const parts = [];
      if (account.image_cooldown_until) parts.push(`生图 ${this.resetText(account.image_cooldown_until)}`);
      if (account.upload_cooldown_until) parts.push(`上传 ${this.resetText(account.upload_cooldown_until)}`);
      return parts.join(" · ");
    },

    cooldownTip(account) {
      if (!account) return "";
      const lines = [];
      if (account.image_cooldown_until) lines.push(`生图冷却至 ${fmtTime(account.image_cooldown_until)}`);
      if (account.upload_cooldown_until) lines.push(`上传冷却至 ${fmtTime(account.upload_cooldown_until)}`);
      if (account.cooldown_reason) lines.push(account.cooldown_reason);
      return lines.join("；");
    },

    async clearCooldown(account) {
      if (!account) return;
      this.busy = account.access_token;
      try {
        const data = await api("/api/accounts/cooldown/clear", { method: "POST", body: { access_token: account.access_token } });
        this.syncAccountItem(account.access_token, data.item);
        toast("已解除该账号冷却", "info");
      } catch (error) {
        if (isAccountNotFoundError(error)) this.closeModalsForAccount(account);
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true, keepSelection: true });
        } finally {
          this.busy = "";
        }
      }
    },

    async refreshQuota(account) {
      if (!account) return;
      this.busy = account.access_token;
      try {
        const data = await api("/api/accounts/quota/refresh", { method: "POST", body: { access_token: account.access_token } });
        const item = data.item || account;
        this.syncAccountItem(account.access_token, data.item);
        const status = item.effective_status || item.status || "";
        const summary = [status, item.type].filter(Boolean).join(" · ");
        toast(summary ? `已刷新：${summary}` : "已刷新账号状态与套餐", "success");
      } catch (error) {
        if (isAccountNotFoundError(error)) this.closeModalsForAccount(account);
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true, keepSelection: true });
        } finally {
          this.busy = "";
        }
      }
    },

    accountKey(account) {
      return account?.email || account?.access_token || "";
    },

    get actionMenuAccount() {
      if (!this.actionMenuKey) return null;
      return this.items.find((item) => this.accountKey(item) === this.actionMenuKey) || this.actionMenuFallback;
    },

    get hasRowActionBusy() {
      return Object.keys(this.rowActionBusy).length > 0;
    },

    isActionMenuOpen(account) {
      const key = this.accountKey(account);
      return Boolean(key && this.actionMenuKey === key);
    },

    isRowActionBusy(account) {
      const key = this.accountKey(account);
      return Boolean(key && this.rowActionBusy[key]);
    },

    rowActionBusyText(account) {
      const action = this.rowActionBusy[this.accountKey(account)];
      return {
        "memory-query": "正在查询记忆…",
        "memory-on": "正在开启记忆…",
        "memory-off": "正在关闭记忆…",
        "clear-conversations": "正在清空聊天记录…",
      }[action] || "正在执行…";
    },

    setRowActionBusy(key, action) {
      if (!key) return;
      this.rowActionBusy = { ...this.rowActionBusy, [key]: action };
    },

    clearRowActionBusy(key) {
      if (!key || !this.rowActionBusy[key]) return;
      const next = { ...this.rowActionBusy };
      delete next[key];
      this.rowActionBusy = next;
    },

    registerActionMenu(el) {
      if (!el || actionMenuEl === el) return;
      actionMenuEl = el;
      bindPopover(el, null, null, 220, { align: "right", minWidth: false });
      el.addEventListener("toggle", (event) => {
        if (event.newState === "closed" && !isPopoverOpen(el)) {
          this.actionMenuKey = "";
          this.actionMenuFallback = null;
          actionMenuTrigger = null;
        }
      });
    },

    positionActionMenu() {
      if (!actionMenuEl || !actionMenuTrigger || !isPopoverOpen(actionMenuEl)) return;
      anchor(actionMenuTrigger, actionMenuEl, 220, { align: "right", minWidth: false });
    },

    closeActionMenu() {
      if (actionMenuEl && isPopoverOpen(actionMenuEl)) {
        try {
          actionMenuEl.hidePopover();
        } catch {}
      }
      this.actionMenuKey = "";
      this.actionMenuFallback = null;
      actionMenuTrigger = null;
    },

    prepareActionMenuToggle(account) {
      const key = this.accountKey(account);
      if (key && this.isActionMenuOpen(account)) {
        skipActionMenuToggleKey = key;
        skipActionMenuToggleAt = Date.now();
      } else {
        skipActionMenuToggleKey = "";
        skipActionMenuToggleAt = 0;
      }
    },

    toggleActionMenu(account, trigger) {
      const key = this.accountKey(account);
      if (!key || !actionMenuEl || !trigger) return;
      if (skipActionMenuToggleKey === key && Date.now() - skipActionMenuToggleAt < 500) {
        skipActionMenuToggleKey = "";
        skipActionMenuToggleAt = 0;
        this.closeActionMenu();
        return;
      }
      skipActionMenuToggleKey = "";
      skipActionMenuToggleAt = 0;
      if (this.isActionMenuOpen(account) && isPopoverOpen(actionMenuEl)) {
        this.closeActionMenu();
        return;
      }
      this.actionMenuKey = key;
      this.actionMenuFallback = account;
      actionMenuTrigger = trigger;
      updatePopoverTrigger(actionMenuEl, trigger);
      if (!isPopoverOpen(actionMenuEl)) {
        actionMenuEl.showPopover();
      }
      this.positionActionMenu();
      this.$nextTick(() => this.positionActionMenu());
    },

    async runRowAction(action) {
      const account = this.actionMenuAccount;
      this.closeActionMenu();
      if (!account) return;
      if (action === "memory-query") return this.queryAccountMemory(account);
      if (action === "memory-on") return this.toggleAccountMemory(account, true);
      if (action === "memory-off") return this.toggleAccountMemory(account, false);
      if (action === "clear-conversations") return this.clearAccountConversations(account);
    },

    memoryState(account) {
      return this.memoryStates[this.accountKey(account)] || null;
    },

    setMemoryState(account, patch) {
      const key = this.accountKey(account);
      if (!key) return;
      const prev = this.memoryStates[key] || { enabled: null, optedOut: null, checkedAt: "", error: "" };
      this.memoryStates = { ...this.memoryStates, [key]: { ...prev, ...patch } };
    },

    memoryBadgeText(account) {
      const state = this.memoryState(account);
      if (!state || state.enabled == null) return "未查询";
      return state.enabled ? "已开启" : "已关闭";
    },

    memoryBadgeClass(account) {
      const state = this.memoryState(account);
      if (!state || state.enabled == null) return "badge-neutral";
      return state.enabled ? "badge-success" : "badge-neutral";
    },

    syncAccountItem(oldToken, nextItem) {
      if (!nextItem) return;
      const idx = this.items.findIndex((item) => item.access_token === oldToken || (nextItem.email && item.email === nextItem.email));
      if (idx >= 0) this.items.splice(idx, 1, nextItem);
      if (this.detail && (this.detail.access_token === oldToken || (nextItem.email && this.detail.email === nextItem.email))) this.detail = nextItem;
      if (this.edit.open && this.edit.account && (this.edit.account.access_token === oldToken || (nextItem.email && this.edit.account.email === nextItem.email))) this.edit.account = nextItem;
      if (oldToken && nextItem.access_token && oldToken !== nextItem.access_token) {
        this.selected = this.selected.map((token) => token === oldToken ? nextItem.access_token : token);
      }
    },

    async queryAccountMemory(account) {
      if (!account || this.isRowActionBusy(account)) return;
      const busyKey = this.accountKey(account);
      this.setRowActionBusy(busyKey, "memory-query");
      try {
        const data = await api("/api/accounts/memory/query", { method: "POST", body: { access_token: account.access_token } });
        this.syncAccountItem(account.access_token, data.item);
        this.setMemoryState(data.item || account, {
          enabled: Boolean(data.memory_enabled),
          optedOut: typeof data.memory_opted_out === "boolean" ? data.memory_opted_out : null,
          checkedAt: new Date().toISOString(),
          error: "",
        });
        toast(data.memory_enabled ? "记忆状态：已开启" : "记忆状态：已关闭", "info");
      } catch (error) {
        if (isAccountNotFoundError(error)) this.closeModalsForAccount(account);
        else this.setMemoryState(account, { error: error.message });
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true, keepSelection: true });
        } finally {
          this.clearRowActionBusy(busyKey);
        }
      }
    },

    async toggleAccountMemory(account, enabled) {
      if (!account || this.isRowActionBusy(account)) return;
      const busyKey = this.accountKey(account);
      this.setRowActionBusy(busyKey, enabled ? "memory-on" : "memory-off");
      try {
        const data = await api("/api/accounts/memory/update", { method: "POST", body: { access_token: account.access_token, enabled } });
        this.syncAccountItem(account.access_token, data.item);
        this.setMemoryState(data.item || account, {
          enabled: Boolean(data.memory_enabled),
          optedOut: typeof data.memory_opted_out === "boolean" ? data.memory_opted_out : null,
          checkedAt: new Date().toISOString(),
          error: "",
        });
        toast(data.memory_enabled ? "已开启该账号的记忆功能" : "已关闭该账号的记忆功能", "success");
      } catch (error) {
        if (isAccountNotFoundError(error)) this.closeModalsForAccount(account);
        else this.setMemoryState(account, { error: error.message });
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true, keepSelection: true });
        } finally {
          this.clearRowActionBusy(busyKey);
        }
      }
    },

    async clearAccountConversations(account) {
      if (!account || this.isRowActionBusy(account)) return;
      const name = account.email || "当前账号";
      if (!await confirmDialog({ title: "清空聊天记录", text: `将清空「${name}」在官网的全部历史聊天记录，清空后无法恢复。`, ok: "确认清空" })) return;
      const busyKey = this.accountKey(account);
      this.setRowActionBusy(busyKey, "clear-conversations");
      try {
        const data = await api("/api/accounts/conversations/clear", { method: "POST", body: { access_token: account.access_token } });
        this.syncAccountItem(account.access_token, data.item);
        toast("已清空该账号的全部聊天记录", "success");
      } catch (error) {
        if (isAccountNotFoundError(error)) this.closeModalsForAccount(account);
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true, keepSelection: true });
        } finally {
          this.clearRowActionBusy(busyKey);
        }
      }
    },

    get batchProgress() {
      return this.batch.total ? Math.round(this.batch.done / this.batch.total * 100) : 0;
    },

    get batchStatusText() {
      if (this.batch.running) return "执行中";
      if (!this.batch.failed) return "已完成";
      return this.batch.succeeded ? "部分失败" : "全部失败";
    },

    get batchStatusClass() {
      if (this.batch.running) return "badge-info";
      if (!this.batch.failed) return "badge-success";
      return this.batch.succeeded ? "badge-warning" : "badge-error";
    },

    get batchProgressClass() {
      if (!this.batch.failed) return "progress-neutral";
      return this.batch.succeeded ? "progress-warning" : "progress-error";
    },

    batchRowStatusText(status) {
      return { pending: "等待中", running: "处理中", success: "成功", error: "失败" }[status] || "等待中";
    },

    batchRowBadgeClass(status) {
      return { pending: "badge-neutral", running: "badge-info", success: "badge-success", error: "badge-error" }[status] || "badge-neutral";
    },

    selectedAccounts() {
      const byToken = new Map(this.items.map((item) => [item.access_token, item]));
      return this.selected.map((token) => byToken.get(token) || { access_token: token, email: "" });
    },

    async runBatchMemory(enabled) {
      const accounts = this.selectedAccounts();
      if (!accounts.length) return;
      await this.executeBatchRows(enabled ? "memory_on" : "memory_off", enabled ? "批量开启记忆" : "批量关闭记忆", accounts);
    },

    async runBatchClearConversations() {
      const accounts = this.selectedAccounts();
      if (!accounts.length) return;
      if (!await confirmDialog({ title: "批量清空聊天记录", text: `将清空所选 ${accounts.length} 个账号在官网的全部历史聊天记录，清空后无法恢复。`, ok: "确认清空" })) return;
      await this.executeBatchRows("clear_conversations", "批量清空聊天记录", accounts);
    },

    async retryBatchFailed() {
      if (this.batch.running) return;
      const failedAccounts = this.batch.rows.filter((row) => row.status === "error").map((row) => row.account);
      if (!failedAccounts.length) return;
      await this.executeBatchRows(this.batch.action, this.batch.title, failedAccounts);
    },

    async executeBatchRows(action, title, accounts) {
      const rows = accounts.map((account, index) => ({
        key: `${this.accountKey(account)}-${index}`,
        account,
        label: account.email || `账号 ${index + 1}`,
        status: "pending",
        message: "",
      }));
      this.batch = { open: true, action, title, running: true, total: rows.length, done: 0, succeeded: 0, failed: 0, rows };

      const concurrency = Math.min(3, rows.length);
      let cursor = 0;
      const worker = async () => {
        while (cursor < rows.length) {
          const idx = cursor++;
          const row = this.batch.rows[idx];
          const account = row.account;
          row.status = "running";
          row.message = "";
          try {
            if (action === "memory_on" || action === "memory_off") {
              const enabled = action === "memory_on";
              const data = await api("/api/accounts/memory/update", { method: "POST", body: { access_token: account.access_token, enabled } });
              const nextAccount = data.item || account;
              row.account = nextAccount;
              this.syncAccountItem(account.access_token, data.item);
              this.setMemoryState(nextAccount, {
                enabled: Boolean(data.memory_enabled),
                optedOut: typeof data.memory_opted_out === "boolean" ? data.memory_opted_out : null,
                checkedAt: new Date().toISOString(),
                error: "",
              });
              row.message = data.memory_enabled ? "记忆已开启" : "记忆已关闭";
            } else {
              const data = await api("/api/accounts/conversations/clear", { method: "POST", body: { access_token: account.access_token } });
              row.account = data.item || account;
              this.syncAccountItem(account.access_token, data.item);
              row.message = "聊天记录已清空";
            }
            row.status = "success";
            this.batch.succeeded++;
          } catch (error) {
            row.status = "error";
            row.message = error.message || "执行失败";
            this.batch.failed++;
            if (isAccountNotFoundError(error)) this.closeModalsForAccount(account);
          } finally {
            this.batch.done++;
          }
        }
      };

      await Promise.all(Array.from({ length: concurrency }, () => worker()));
      this.batch.running = false;
      await this.loadAccounts({ silent: true, keepSelection: true });
    },

    async loadModels(refresh) {
      this.models.open = true;
      this.models.loading = true;
      try {
        this.models.items = (await api(`/v1/models${refresh ? "?refresh=true" : ""}`)).data;
      } catch (error) {
        toast(error.message);
      } finally {
        this.models.loading = false;
      }
    },

    openEdit(account) {
      const editableStatus = this.editStatuses.includes(account.status) ? account.status : "正常";
      this.edit = { open: true, account, status: editableStatus, proxy: account.proxy, saving: false, testing: false };
    },

    async testProxy() {
      this.edit.testing = true;
      try {
        const { result } = await api("/api/proxy/test", { method: "POST", body: { url: this.edit.proxy } });
        result.ok ? toast(`代理可用，耗时 ${result.latency_ms} ms，状态码 ${result.status}`, "info") : toast(`代理不可用：${result.error}`);
      } catch (error) {
        toast(error.message);
      } finally {
        this.edit.testing = false;
      }
    },

    async saveEdit() {
      const target = this.edit.account;
      if (!target) return;
      this.edit.saving = true;
      try {
        const data = await api("/api/accounts/update", { method: "POST", body: { access_token: target.access_token, status: this.edit.status, proxy: this.edit.proxy } });
        this.syncAccountItem(target.access_token, data.item);
        this.edit.open = false;
      } catch (error) {
        if (isAccountNotFoundError(error)) this.closeModalsForAccount(target);
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true, keepSelection: true });
        } finally {
          this.edit.saving = false;
        }
      }
    },

    /* ---------- 导入 ---------- */
    get importTitle() {
      return { menu: "导入账号", oauth: "登录已有账号", token: "导入 Access Token", session: "导入 Session JSON", codex: "导入 Codex 认证 JSON", files: "导入账号 JSON 文件" }[this.imp.method];
    },

    get tokenList() {
      return this.imp.tokens.split(/\r?\n/).filter(Boolean);
    },

    openImport() {
      this.imp = { open: true, method: "menu", tokens: "", session: "", codex: "", email: "", oauth: null, callback: "", starting: false, submitting: false };
    },

    gotoSource(tab) {
      this.imp.open = false;
      this.tab = tab;
    },

    async submitImport(path, body) {
      this.imp.submitting = true;
      try {
        const data = await api(path, { method: "POST", body });
        this.imp.open = false;
        toast(importText(data), data.errors.length ? "error" : "info");
      } catch (error) {
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true });
        } finally {
          this.imp.submitting = false;
        }
      }
    },

    importTyped() {
      try {
        const { method, session, codex } = this.imp;
        if (method === "token") return this.submitImport("/api/accounts", this.tokenList.map((access_token) => ({ access_token })));
        if (method === "session") return this.submitImport("/api/accounts", [{ access_token: JSON.parse(session).accessToken }]);
        if (method === "codex") return this.submitImport("/api/accounts", [accountOf(JSON.parse(codex))]);
        return this.submitImport("/api/accounts/oauth/finish", { session_id: this.imp.oauth.session_id, callback: this.imp.callback });
      } catch (error) {
        toast(`内容格式不正确：${error.message}`);
      }
    },

    async readTxt(event) {
      const file = event.target.files[0];
      event.target.value = "";
      this.imp.tokens = [...this.tokenList, ...(await file.text()).split(/\r?\n/).filter(Boolean)].join("\n");
    },

    async readJsonFiles(event) {
      const files = [...event.target.files];
      event.target.value = "";
      try {
        const results = await Promise.all(files.map(async (file) => {
          const value = JSON.parse(await file.text());
          const list = Array.isArray(value) ? value : accountOf(value) ? [value] : value.accounts ?? value.items ?? [];
          return list.map(accountOf).filter(Boolean);
        }));
        const accounts = results.flat();
        const failed = results.filter((list) => !list.length).length;
        if (!accounts.length) return toast("所选文件中没有可导入的账号");
        if (await confirmDialog({ title: "确认导入", text: `识别到 ${accounts.length} 个账号${failed ? `，${failed} 个文件未识别` : ""}。`, ok: "导入", danger: false })) await this.submitImport("/api/accounts", accounts);
      } catch (error) {
        toast(`读取文件失败：${error.message}`);
      }
    },

    async startOAuth() {
      this.imp.starting = true;
      try {
        this.imp.oauth = await api("/api/accounts/oauth/start", { method: "POST", body: { email_hint: this.imp.email } });
        this.imp.callback = "";
        open(this.imp.oauth.authorize_url, "_blank", "noopener,noreferrer");
      } catch (error) {
        toast(error.message);
      } finally {
        this.imp.starting = false;
      }
    },

    /* ---------- 远程来源 ---------- */
    get sources() {
      return this[SOURCES[this.tab].key];
    },

    async loadSources(tab) {
      const { key, path } = SOURCES[tab];
      const hadRunning = Array.isArray(this[key]) && this[key].some((item) => ["pending", "running"].includes(item.import_job?.status));
      try {
        const nextItems = (await api(path))[key];
        if (gone) return;
        this[key] = nextItems;
        const stillRunning = nextItems.some((item) => ["pending", "running"].includes(item.import_job?.status));
        this.watchJobs(tab);
        if (hadRunning && !stillRunning && this.tab === "accounts") {
          await this.loadAccounts({ silent: true, keepSelection: true });
        }
      } catch (error) {
        if (!gone && this.tab === tab) toast(error.message);
      }
    },

    watchJobs(tab) {
      clearTimeout(timers[tab]);
      if (gone) return;
      if (Array.isArray(this[SOURCES[tab].key]) && this[SOURCES[tab].key].some((item) => ["pending", "running"].includes(item.import_job?.status))) {
        timers[tab] = setTimeout(() => this.loadSources(tab), 1500);
      }
    },

    progress: (job) => job.total ? Math.round(job.completed / job.total * 100) : 0,

    openSourceForm(item) {
      if (this.tab === "cpa") {
        this.poolForm = { open: true, id: item?.id ?? "", name: item?.name ?? "", base_url: item?.base_url ?? "", secret: "", show: false, saving: false };
        return;
      }
      this.serverForm = { open: true, id: item?.id ?? "", name: item?.name ?? "", base_url: item?.base_url ?? "", auth: item?.has_api_key ? "api_key" : "password", email: item?.email ?? "", password: "", api_key: "", group_id: item?.group_id ?? "", show: false, groups: null, loadingGroups: false, saving: false };
    },

    async savePool() {
      const form = this.poolForm;
      form.saving = true;
      try {
        const body = { name: form.name, base_url: form.base_url, ...(form.secret && { secret_key: form.secret }) };
        this.pools = (await api(form.id ? `/api/cpa/pools/${form.id}` : "/api/cpa/pools", { method: "POST", body })).pools;
        form.open = false;
      } catch (error) {
        toast(error.message);
      } finally {
        form.saving = false;
      }
    },

    async saveServer() {
      const form = this.serverForm;
      const password = form.auth === "password";
      form.saving = true;
      try {
        const body = form.id
          ? { name: form.name, base_url: form.base_url, group_id: form.group_id, ...(password ? { email: form.email, api_key: "", ...(form.password && { password: form.password }) } : { email: "", password: "", ...(form.api_key && { api_key: form.api_key }) }) }
          : { name: form.name, base_url: form.base_url, group_id: form.group_id, email: password ? form.email : "", password: password ? form.password : "", api_key: password ? "" : form.api_key };
        this.servers = (await api(form.id ? `/api/sub2api/servers/${form.id}` : "/api/sub2api/servers", { method: "POST", body })).servers;
        form.open = false;
      } catch (error) {
        toast(error.message);
      } finally {
        form.saving = false;
      }
    },

    async loadGroups() {
      const form = this.serverForm;
      form.loadingGroups = true;
      try {
        const { groups } = await api(`/api/sub2api/servers/${form.id}/groups`);
        if (!groups.length) toast("对方服务没有配置分组", "info");
        form.groups = groups.length ? groups : null;
      } catch (error) {
        toast(error.message);
      } finally {
        form.loadingGroups = false;
      }
    },

    groupLabel: (group) => `${group.name || `分组 ${group.id}`}${group.platform ? `（${group.platform}）` : ""}${group.account_count ? ` · ${group.active_account_count}/${group.account_count}` : ""}`,

    async removeSource(item) {
      if (!await confirmDialog({ title: "删除连接", text: `删除「${item.name || item.base_url}」后，已导入的账号不受影响。`, ok: "删除" })) return;
      const { key, path } = SOURCES[this.tab];
      try {
        this[key] = (await api(`${path}/${item.id}`, { method: "DELETE" }))[key];
      } catch (error) {
        toast(error.message);
      }
    },

    async browse(item) {
      this.syncing = item.id;
      try {
        this.browser = { open: false, kind: this.tab, source: item, rows: [], total: 0, selected: [], query: "", page: 1, size: 50, starting: false };
        if (this.tab === "cpa") this.browser.rows = (await api(`/api/cpa/pools/${item.id}/files`)).files.map((file) => ({ key: file.name, title: file.email || file.name, meta: file.name }));
        else await this.loadBrowser();
        this.browser.open = true;
      } catch (error) {
        toast(error.message);
      } finally {
        this.syncing = "";
      }
    },

    /** Sub2API 账号太多，按页向对方服务读取；CPA 文件少，一次读完后本地筛选。 */
    async loadBrowser() {
      const { source, page, size, query } = this.browser;
      const { accounts, total } = await api(`/api/sub2api/servers/${source.id}/accounts?page=${page}&size=${size}&search=${encodeURIComponent(query)}`);
      const rows = accounts.map((account) => ({ key: String(account.id), title: account.email || account.name || account.id, meta: `ID ${account.id}${account.expires_at ? ` · ${dayjs(account.expires_at).format("YYYY-MM-DD HH:mm")} 过期` : ""}`, plan: account.plan_type, status: account.status }));
      Object.assign(this.browser, { rows, total });
    },

    async reloadBrowser() {
      if (this.browser.kind === "cpa") return;
      try {
        await this.loadBrowser();
      } catch (error) {
        toast(error.message);
      }
    },

    get browserTotal() {
      return this.browser.kind === "cpa" ? this.browserRows.length : this.browser.total;
    },

    get browserRows() {
      if (this.browser.kind !== "cpa") return this.browser.rows;
      const query = this.browser.query.toLowerCase();
      return this.browser.rows.filter((row) => `${row.title} ${row.meta} ${row.plan ?? ""}`.toLowerCase().includes(query));
    },

    get browserPage() {
      if (this.browser.kind !== "cpa") return this.browser.rows;
      const { page, size } = this.browser;
      return this.browserRows.slice((page - 1) * size, page * size);
    },

    get browserAll() {
      return this.browserRows.length > 0 && this.browserRows.every((row) => this.browser.selected.includes(row.key));
    },

    toggleBrowserAll() {
      const keys = this.browserRows.map((row) => row.key);
      this.browser.selected = this.browserAll ? this.browser.selected.filter((key) => !keys.includes(key)) : [...new Set([...this.browser.selected, ...keys])];
    },

    async startSourceImport(all) {
      const { kind, source, selected, query } = this.browser;
      const { key, path, body } = SOURCES[kind];
      this.browser.starting = true;
      try {
        const { import_job } = await api(`${path}/${source.id}/import`, { method: "POST", body: all ? { all: true, search: query } : { [body]: selected } });
        this[key] = this[key].map((item) => item.id === source.id ? { ...item, import_job } : item);
        this.browser.open = false;
        this.watchJobs(kind);
      } catch (error) {
        toast(error.message);
      } finally {
        this.browser.starting = false;
      }
    },
  };
});

/* ---------- 页面：keys ---------- */
const DEFAULT_KEY_PLANS = ["free", "plus", "team", "pro", "self_serve_business_prolite"];
const PLAN_LABELS = {
  free: "Free",
  plus: "Plus",
  team: "Team",
  pro: "Pro",
  go: "Go",
  edu: "Edu",
  enterprise: "Enterprise",
  self_serve_business_prolite: "Business Pro Lite",
};

function formatPlanLabel(value) {
  const key = String(value ?? "").trim().toLowerCase();
  if (!key) return "—";
  if (PLAN_LABELS[key]) return PLAN_LABELS[key];
  return key
    .split(/[_-]+/)
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join(" ");
}

function formatPlanMeta(value) {
  const key = String(value ?? "").trim().toLowerCase();
  return key.includes("_") || key.includes("-") ? key : "";
}

function uniquePlans(list) {
  const result = [];
  const seen = new Set();
  for (const raw of list) {
    const value = String(raw ?? "").trim().toLowerCase();
    if (!value || seen.has(value)) continue;
    seen.add(value);
    result.push(value);
  }
  return result;
}

Alpine.data("keys", () => ({
  items: [],
  plans: [...DEFAULT_KEY_PLANS],
  loading: true,
  query: "",
  page: 1,
  size: 20,
  form: { open: false, id: "", name: "", key: "", plan: ["free"], route: ["web"], error: "", saving: false },

  async init() {
    await this.load();
  },

  applyResponse(data) {
    this.items = Array.isArray(data?.items) ? data.items : [];
    if (Array.isArray(data?.plans) && data.plans.length) {
      this.plans = uniquePlans([...DEFAULT_KEY_PLANS, ...data.plans]);
    }
  },

  async load() {
    try {
      this.applyResponse(await api("/api/auth/users"));
    } catch (error) {
      toast(error.message);
    } finally {
      this.loading = false;
    }
  },

  get planOptions() {
    return uniquePlans([
      ...DEFAULT_KEY_PLANS,
      ...(this.plans ?? []),
      ...(Array.isArray(this.form.plan) ? this.form.plan : []),
    ]);
  },

  planLabel(value) {
    return formatPlanLabel(value);
  },

  planMeta(value) {
    return formatPlanMeta(value);
  },

  get filtered() {
    return this.items.filter((item) => item.name.includes(this.query) || item.key.includes(this.query));
  },

  get paged() {
    return this.filtered.slice((this.page - 1) * this.size, this.page * this.size);
  },

  openForm(item) {
    const plan = Array.isArray(item?.plan) && item.plan.length ? [...item.plan] : ["free"];
    const route = Array.isArray(item?.route) && item.route.length ? [...item.route] : ["web"];
    this.form = { open: true, id: item?.id ?? "", name: item?.name ?? "", key: item?.key ?? "", plan, route, error: "", saving: false };
  },

  async save() {
    this.form.saving = true;
    try {
      const body = { name: this.form.name, key: this.form.key, plan: this.form.plan, route: this.form.route };
      this.applyResponse(await api(this.form.id ? `/api/auth/users/${this.form.id}` : "/api/auth/users", { method: "POST", body }));
      this.form.open = false;
    } catch (error) {
      this.form.error = error.message;
    } finally {
      this.form.saving = false;
    }
  },

  async toggle(item, enabled) {
    try {
      this.applyResponse(await api(`/api/auth/users/${item.id}`, { method: "POST", body: { enabled } }));
    } catch (error) {
      toast(error.message);
      await this.load();
    }
  },

  async remove(item) {
    if (!await confirmDialog({ title: "删除密钥", text: `删除「${item.name || item.key}」后，使用它的调用会立即失效。`, ok: "删除" })) return;
    try {
      this.applyResponse(await api(`/api/auth/users/${item.id}`, { method: "DELETE" }));
    } catch (error) {
      toast(error.message);
    }
  },
}));

/* ---------- 页面：gallery ---------- */
Alpine.data("gallery", () => ({
  items: [],
  storage: null,
  loading: true,
  busy: null,
  query: "",
  range: [],
  view: "card",
  page: 1,
  size: 12,
  selected: [],
  byDate: { open: false, date: "" },
  cleanup: { open: false, target: 500 },

  init() {
    this.load();
  },

  get filters() {
    const [start_date, end_date] = this.range;
    const query = this.query.trim();
    return { query, start_date, end_date };
  },

  get filtered() {
    return Boolean(this.query.trim() || this.range.length);
  },

  get paged() {
    return this.items.slice((this.page - 1) * this.size, this.page * this.size);
  },

  get pageSelected() {
    return this.paged.length > 0 && this.paged.every((item) => this.selected.includes(item.rel));
  },

  get allSelected() {
    return this.items.length > 0 && this.items.every((item) => this.selected.includes(item.rel));
  },

  imageMeta(item) {
    return [fmtBytes(item.size), item.width && item.height ? `${item.width} × ${item.height}` : ""].filter(Boolean).join(" · ");
  },

  async load(resetPage = false) {
    this.loading = true;
    try {
      const [list, storage] = await Promise.all([api(`/api/images?${new URLSearchParams(Object.entries(this.filters).filter(([, value]) => value))}`), api("/api/images/storage")]);
      this.items = list.items;
      this.storage = storage;
      this.selected = this.selected.filter((rel) => list.items.some((item) => item.rel === rel));
      const maxPage = Math.max(1, Math.ceil(this.items.length / this.size));
      this.page = resetPage ? 1 : Math.min(this.page, maxPage);
    } catch (error) {
      toast(error.message);
    } finally {
      this.loading = false;
    }
  },

  async run(name, task) {
    this.busy = name;
    try {
      await task();
    } catch (error) {
      toast(error.message);
    } finally {
      this.busy = null;
    }
  },

  toggle(rels, checked) {
    this.selected = checked ? [...new Set([...this.selected, ...rels])] : this.selected.filter((rel) => !rels.includes(rel));
  },

  preview(item) {
    lightbox(this.items.map((row) => ({ src: row.url, meta: this.imageMeta(row), prompt: row.prompt || "" })), this.items.indexOf(item));
  },

  download(item) {
    this.run(`download:${item.rel}`, async () => saveBlob(await api.blob(`/api/images/download/${item.rel}`), item.name));
  },

  downloadSelected() {
    const paths = [...this.selected];
    if (!paths.length) return;
    this.run("download", async () => saveBlob(await api.blob("/api/images/download", { method: "POST", body: { paths } }), "images.zip"));
  },

  async remove(body, title, text) {
    if (!await confirmDialog({ title, text, ok: "删除" })) return;
    const payload = body.paths ? { ...body, paths: [...body.paths] } : body;
    await this.run("delete", async () => {
      await api("/api/images/delete", { method: "POST", body: payload });
      await this.load();
    });
  },

  async removeByDate() {
    await this.run("delete", async () => {
      await api("/api/images/delete", { method: "POST", body: { end_date: this.byDate.date, all_matching: true } });
      this.byDate.open = false;
      await this.load();
    });
  },

  compress() {
    this.run("compress", async () => {
      const result = await api("/api/images/storage/compress", { method: "POST" });
      toast(`已压缩 ${result.compressed} 张图片，节省 ${fmtBytes(result.saved_bytes)}`, "info");
      await this.load();
    });
  },

  async cleanupSpace() {
    await this.run("cleanup", async () => {
      const result = await api(`/api/images/storage/cleanup-to-target?target_free_mb=${this.cleanup.target}&dry_run=false`, { method: "POST" });
      this.cleanup.open = false;
      toast(`已删除 ${result.removed} 张图片，释放 ${result.freed_mb} MB`, "info");
      await this.load();
    });
  },
}));

/* ---------- 页面：logs ---------- */
const LOG_STATUS = {
  running: { label: "调用中", title: "调用中", icon: "loader-circle", tone: "text-info", badge: "badge-info", bar: "progress-info" },
  failed: { label: "失败", title: "调用失败", icon: "circle-x", tone: "text-danger", badge: "badge-error", bar: "progress-error" },
  success: { label: "完成", title: "调用完成", icon: "circle-check", tone: "text-success", badge: "badge-success", bar: "progress-success" },
};

const LOG_FIELDS = {
  duration_ms: "耗时（毫秒）",
  endpoint: "调用地址",
  key_id: "令牌 ID",
  key_name: "令牌名称",
  model: "模型",
  request_text: "请求内容",
  role: "角色",
  stage: "当前阶段",
  started_at: "开始时间",
  status: "状态",
  updated_at: "更新时间",
};

Alpine.data("logs", () => {
  let timer;

  return {
    items: [],
    total: 0,
    page: 1,
    size: 10,
    range: [],
    selected: [],
    loading: true,
    error: "",
    auto: true,
    interval: "5",
    detail: null,
    detailTab: "overview",
    refreshedAt: "",
    label: (key) => LOG_FIELDS[key] ?? key,
    status: (log) => LOG_STATUS[log.detail.status],
    urls: (log) => log.detail.urls ?? [],
    thumb: (url) => url.replace("/images/", "/image-thumbnails/"),
    duration: (log) => log.detail.status === "running" ? Date.now() - dayjs(log.detail.started_at).valueOf() : log.detail.duration_ms,

    init() {
      this.load();
      this.schedule();
      this.$watch("auto", () => this.schedule());
      this.$watch("interval", () => this.schedule());
    },

    destroy() {
      clearInterval(timer);
    },

    schedule() {
      clearInterval(timer);
      if (this.auto) timer = setInterval(() => document.hidden || this.load(), this.interval * 1000);
    },

    async load() {
      const [start_date, end_date] = this.range;
      try {
        const data = await api(`/api/logs?${new URLSearchParams(Object.entries({ start_date, end_date, page: this.page, page_size: this.size }).filter(([, value]) => value))}`);
        this.items = data.items;
        this.total = data.total;
        if (this.detail) this.detail = data.items.find((log) => log.id === this.detail.id) ?? this.detail;
        this.error = "";
        this.refreshedAt = dayjs().format("HH:mm:ss");
      } catch (error) {
        this.error = error.message;
      } finally {
        this.loading = false;
      }
    },

    go(page, size) {
      Object.assign(this, { page, size, selected: [] });
      this.load();
    },

    get pageSelected() {
      return this.items.length > 0 && this.items.every((log) => this.selected.includes(log.id));
    },

    async remove(ids) {
      if (!await confirmDialog({ title: ids.length > 1 ? "删除所选日志" : "删除日志", text: `删除 ${ids.length} 条日志后无法恢复。`, ok: "删除" })) return;
      try {
        await api("/api/logs/delete", { method: "POST", body: { ids } });
        this.selected = this.selected.filter((id) => !ids.includes(id));
        if (ids.includes(this.detail?.id)) this.detail = null;
        await this.load();
      } catch (error) {
        toast(error.message);
      }
    },

    preview(log, index) {
      lightbox(this.urls(log).map((src) => ({ src })), index);
    },

    get scalars() {
      return Object.entries(this.detail.detail).filter(([key, value]) => !["urls", "events"].includes(key) && typeof value !== "object");
    },

    get json() {
      return JSON.stringify(this.detail.detail, null, 2);
    },

    format: (value) => typeof value === "object" ? JSON.stringify(value) : String(value),
  };
});

/* ---------- 页面：settings ---------- */
/** 左侧分组：保存时只提交有改动的分组字段，服务端按字段合并。 */
const SETTING_TABS = [
  { key: "global", label: "全局设置", fields: ["image_model_name", "default_upstream_model_name", "default_thinking_effort", "image_codex_model", "image_codex_image_model", "global_system_prompt"] },
  { key: "account", label: "账号维护", fields: ["refresh_account_interval_minute", "auto_remove_invalid_accounts"] },
  { key: "image", label: "图片生成", fields: ["base_url", "image_retention_days", "image_poll_timeout_secs", "image_account_concurrency", "image_account_retries", "image_account_daily_limit", "image_strip_metadata", "remove_conversation_after_result"] },
  { key: "storage", label: "图片存储", fields: ["image_storage"] },
  { key: "proxy", label: "网络代理", fields: ["proxy"] },
  { key: "clearance", label: "FlareSolverr", fields: ["proxy_runtime"] },
];

Alpine.data("settings", () => ({
  tabs: SETTING_TABS,
  tab: "global",
  config: null,
  saved: null,
  busy: "",
  targetUrl: "https://chatgpt.com",
  results: {},
  onOff: [[true, "开启"], [false, "关闭"]],
  thinking: [["auto", "自动"], ["standard", "标准"], ["extended", "扩展"], ["max", "最大"]],
  storageModes: [["local", "仅本机"], ["webdav", "仅 WebDAV"], ["both", "本机和 WebDAV"]],
  egressModes: [["direct", "直连"], ["single_proxy", "单代理 / WARP"]],
  clearanceModes: [["none", "不启用"], ["manual", "手动 Cookie"], ["flaresolverr", "FlareSolverr"]],
  imageNumbers: [
    { key: "image_retention_days", label: "图片保存时长", desc: "超过该天数的本机、WebDAV 及上传参考图会自动清理。", unit: "天" },
    { key: "image_poll_timeout_secs", label: "图片轮询超时", desc: "等待单次图片生成结果的最长时间。", unit: "秒" },
    { key: "image_account_concurrency", label: "单账号图片并发", desc: "同一账号同时进行的图片任务数量上限。", unit: "个" },
    { key: "image_account_retries", label: "失败换号重试", desc: "生图失败（内容违规除外）时更换账号重试的次数，0 为不重试。", unit: "次" },
    { key: "image_account_daily_limit", label: "单号每日生图软上限", desc: "按北京时间自然日统计的保护上限，0 表示不限制（推荐，由上游真实反馈动态冷却）。", unit: "张" },
  ],
  clearanceNumbers: [
    { key: "timeout_sec", label: "获取超时", desc: "单次获取通行凭证允许等待的最长时间。" },
    { key: "refresh_interval", label: "刷新间隔", desc: "通行凭证自动重新获取的间隔。" },
  ],

  init() {
    this.load();
  },

  async load() {
    try {
      const { config } = await api("/api/settings");
      this.config = config;
      this.saved = JSON.parse(JSON.stringify(config));
      this.results = {};
    } catch (error) {
      toast(error.message);
    }
  },

  async run(name, task) {
    this.busy = name;
    try {
      await task();
    } catch (error) {
      toast(error.message);
    } finally {
      this.busy = "";
    }
  },

  isDirty(tab) {
    return SETTING_TABS.find((item) => item.key === tab).fields.some((key) => JSON.stringify(this.config[key]) !== JSON.stringify(this.saved[key]));
  },

  get dirty() {
    return SETTING_TABS.some((item) => this.isDirty(item.key));
  },

  undo() {
    this.config = JSON.parse(JSON.stringify(this.saved));
    this.results = {};
  },

  async save() {
    const fields = SETTING_TABS.filter((item) => this.isDirty(item.key)).flatMap((item) => item.fields);
    if (!fields.length) return;
    const { config } = await api("/api/settings", { method: "POST", body: Object.fromEntries(fields.map((key) => [key, this.config[key]])) });
    fields.forEach((key) => {
      this.config[key] = config[key];
      this.saved[key] = JSON.parse(JSON.stringify(config[key]));
    });
  },

  testProxy() {
    this.run("test-proxy", async () => {
      const { result } = await api("/api/proxy/test", { method: "POST", body: { url: this.config.proxy } });
      this.results.proxy = { ok: result.ok, text: result.ok ? `连接正常：HTTP ${result.status}，${result.latency_ms} ms` : `连接失败：${result.error}` };
    });
  },

  testStorage() {
    this.run("test-storage", async () => {
      await this.save();
      const { result } = await api("/api/image-storage/test", { method: "POST", body: {} });
      this.results.storage = { ok: result.ok, text: result.ok ? `连接可用：HTTP ${result.status}` : `连接失败：${result.error ?? `HTTP ${result.status}`}` };
    });
  },

  syncStorage() {
    this.run("sync", async () => {
      await this.save();
      const { result } = await api("/api/image-storage/sync", { method: "POST", body: {} });
      this.results.storage = { ok: !result.failed, text: `同步完成：上传 ${result.uploaded}，跳过 ${result.skipped}，失败 ${result.failed}` };
    });
  },

  testRuntimeProxy() {
    this.run("test-runtime", async () => {
      await this.save();
      const { result } = await api("/api/proxy/test", { method: "POST", body: { url: "" } });
      this.results.runtime = { ok: result.ok, text: result.ok ? `代理可用：HTTP ${result.status}，${result.latency_ms} ms，来源 ${result.proxy_source}` : `代理不可用：${result.error}（${result.latency_ms} ms）` };
    });
  },

  testClearance() {
    this.run("test-clearance", async () => {
      await this.save();
      const { result } = await api("/api/proxy/clearance/test", { method: "POST", body: { target_url: this.targetUrl } });
      this.results.clearance = { ok: result.ok, text: result.ok ? `获取成功：${result.has_cookies ? "已取得 Cookie" : "未取得 Cookie"}，${result.latency_ms} ms` : `获取失败：${result.error ?? result.status}（${result.latency_ms} ms）` };
    });
  },
}));

/* ---------- 页面：docs ---------- */
const docs = [
  {
    title: "模型列表", method: "GET", path: "/v1/models",
    input: [["Authorization", "header", "Bearer <auth-key>。"]],
    output: [["data", "array", "模型列表，包含 id、object、created、owned_by，生图模型额外带 type 为 image。"]],
    example: (base, key) => `curl ${base}/v1/models \\
  -H "Authorization: Bearer ${key}"`,
  },
  {
    title: "聊天补全", method: "POST", path: "/v1/chat/completions",
    input: [["model", "string", "模型名，例如 gpt-6-mini，也可用于图片兼容场景。"], ["messages", "array", "OpenAI 兼容消息数组。"], ["stream", "boolean", "可选，是否流式返回。"], ["n", "number", "可选，图片兼容场景会解析为生成数量。"]],
    output: [["id", "string", "响应 ID。"], ["choices", "array", "OpenAI 兼容 choices。"], ["usage", "object", "可选，token 使用信息。"]],
    example: (base, key) => `curl ${base}/v1/chat/completions \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${key}" \\
  -d '{"model":"gpt-6-mini","messages":[{"role":"user","content":"你好"}]}'`,
  },
  {
    title: "Responses", method: "POST", path: "/v1/responses",
    input: [["model", "string", "模型名。"], ["input", "string | array | object", "用户输入，图片生成会从中解析提示词。"], ["tools", "array", "可选，传入 web_search 可开启联网搜索。"], ["stream", "boolean", "可选，是否流式返回。"]],
    output: [["id", "string", "响应 ID。"], ["output", "array", "Responses 兼容输出。"], ["status", "string", "响应状态。"]],
    example: (base, key) => `curl ${base}/v1/responses \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${key}" \\
  -d '{"model":"gpt-6-mini","input":"搜索 ChatGPT 最新动态","tools":[{"type":"web_search"}]}'`,
  },
  {
    title: "图片生成", method: "POST", path: "/v1/images/generations",
    input: [["prompt", "string", "图片生成提示词。"], ["model", "string", "可选，默认为生图模型。"], ["n", "number", "可选，生成数量，当前限制 1-4。"], ["size", "string", "可选，图片尺寸。"], ["quality", "string", "可选，默认 auto。"], ["response_format", "string", "可选，默认 b64_json。"]],
    output: [["data", "array", "图片结果列表。"], ["data[].b64_json", "string", "base64 图片内容。"], ["data[].url", "string", "部分配置下返回图片 URL。"]],
    example: (base, key) => `curl ${base}/v1/images/generations \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${key}" \\
  -d '{"model":"gpt-image-2.6","prompt":"一张极简产品海报","n":1}'`,
  },
  {
    title: "图片编辑", method: "POST", path: "/v1/images/edits",
    input: [["image", "file | file[] | URL", "参考图，支持 multipart 上传，也支持 JSON 图片链接。"], ["prompt", "string", "编辑提示词。"], ["model", "string", "可选，默认为生图模型。"], ["n", "number", "可选，生成数量，当前限制 1-4。"], ["size", "string", "可选，图片尺寸。"], ["quality", "string", "可选，默认 auto。"]],
    output: [["data", "array", "编辑后的图片结果列表。"], ["data[].b64_json", "string", "base64 图片内容。"], ["data[].url", "string", "部分配置下返回图片 URL。"]],
    example: (base, key) => `curl ${base}/v1/images/edits \\
  -H "Authorization: Bearer ${key}" \\
  -F "model=gpt-image-2.6" \\
  -F "prompt=改成赛博朋克夜景" \\
  -F "image=@./input.png"`,
  },
  {
    title: "语音合成", method: "POST", path: "/v1/audio/speech",
    input: [["input", "string", "要合成的文本，必填。"], ["voice", "string", "可选，官网音色 juniper/maple/cove/breeze/orbit/glimmer/ember/fathom/vale，也兼容 alloy/ash/coral 等 OpenAI 音色名。"], ["response_format", "string", "可选，音频格式，默认 mp3。"], ["model", "string", "可选，仅回显用途。"]],
    output: [["binary", "audio", "音频二进制内容，Content-Type 形如 audio/mpeg。"], ["error", "object", "失败时返回 { detail: { error } }。"]],
    example: (base, key) => `curl ${base}/v1/audio/speech \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"gpt-tts","input":"你好，这是一段语音合成的测试。","voice":"alloy"}' \\
  --output speech.mp3`,
  },
  {
    title: "语音转写", method: "POST", path: "/v1/audio/transcriptions",
    input: [["file", "file", "音频文件，必填，multipart 上传。"], ["response_format", "string", "可选，传 text 时返回纯文本。"], ["model", "string", "可选，仅回显用途。"]],
    output: [["text", "string", "转写出的文本内容。"]],
    example: (base, key) => `curl ${base}/v1/audio/transcriptions \\
  -H "Authorization: Bearer ${key}" \\
  -F "file=@speech.mp3" \\
  -F "model=gpt-transcribe"`,
  },
  {
    title: "任务状态查询", method: "GET", path: "/api/tasks?type={type}&ids={taskId1,taskId2}",
    input: [["type", "string", "可选，逗号分隔任务类型：image_generation、image_edit。"], ["ids", "string", "可选，逗号分隔数据库任务 ID；不传则返回当前用户任务。"]],
    output: [["items", "array", "任务列表，每个任务的 results 是关系化产物列表。"], ["missing_ids", "string[]", "查询指定 ids 时，返回未找到的任务 ID。"], ["items[].results[].url", "string", "图片或文件下载地址。"]],
    example: (base, key) => `curl "${base}/api/tasks?type=image_generation&ids=<task_id>" \\
  -H "Authorization: Bearer ${key}"`,
  },
];

Alpine.data("docs", () => ({
  docs,
  base: location.origin,
  key: session.get().key,
  models: [],
  guides: [["overview", "接入说明"], ["authentication", "身份认证"], ["models", "可用模型"]],
  active: "overview",

  init() {
    api("/v1/models").then((result) => this.models = result.data.map((model) => model.id)).catch((error) => toast(error.message));
  },

  jump(id) {
    this.active = id;
    document.getElementById(id).scrollIntoView({ behavior: "smooth" });
  },
}));

/* ---------- 路由与全局状态 ---------- */
const ADMIN = "admin";

/** 路由表：page 对应 index.html 中的 <template id="page-<page>"> 与同名 Alpine 组件，role 为可访问角色，bare 表示不显示侧栏。 */
const routes = {
  "/login": { page: "login", bare: true },
  "/overview": { page: "overview", role: ADMIN },
  "/chat": { page: "chat" },
  "/accounts": { page: "accounts", role: ADMIN },
  "/keys": { page: "keys", role: ADMIN },
  "/gallery": { page: "gallery", role: ADMIN },
  "/logs": { page: "logs", role: ADMIN },
  "/settings": { page: "settings", role: ADMIN },
  "/docs": { page: "docs", role: ADMIN },
};

const adminNav = [
  { group: "创作" },
  { path: "/chat", label: "创作台", icon: "message-circle" },
  { group: "管理" },
  { path: "/overview", label: "概览", icon: "layout-dashboard" },
  { path: "/accounts", label: "号池", icon: "users-round" },
  { path: "/keys", label: "密钥", icon: "key-round" },
  { path: "/gallery", label: "图库", icon: "images" },
  { path: "/logs", label: "日志", icon: "scroll-text" },
  { path: "/settings", label: "设置", icon: "settings-2" },
  { group: "文档" },
  { path: "/docs", label: "API", icon: "book-open" },
];

const homeOf = (role) => role === ADMIN ? "/overview" : "/chat";

function parseChangelog(content) {
  return content.split(/^## /m).slice(1).map((block) => {
    const [title, ...lines] = block.split("\n");
    const [version, date = ""] = title.split(" - ");
    const items = lines.flatMap((line) => {
      const match = line.match(/^\+ \[(.+?)\] (.+)$/);
      return match ? [{ type: match[1], content: match[2] }] : [];
    });
    return { version, date, items };
  }).filter((release) => release.items.length);
}

Alpine.store("app", {
  session: session.get(),
  path: "",
  bare: true,
  navOpen: false,
  version: "",
  latest: "",
  releases: [],
  releasesOpen: false,
  checking: false,
  get admin() {
    return this.session?.role === ADMIN;
  },
  get nav() {
    return !this.bare && this.admin;
  },
  get navItems() {
    return adminNav;
  },
  get hasUpdate() {
    const [latest, current] = [this.latest, this.version].map((value) => value.split(".").map(Number));
    const index = latest.findIndex((value, position) => value !== current[position]);
    return Boolean(this.latest) && index >= 0 && latest[index] > current[index];
  },
  async openReleases() {
    this.releasesOpen = true;
    this.checking = true;
    const base = "https://raw.githubusercontent.com/basketikun/chatgpt2api/main";
    const [version, changelog] = await Promise.all([fetch(`${base}/VERSION`).then((r) => r.text()), fetch(`${base}/CHANGELOG.md`).then((r) => r.text())]).finally(() => this.checking = false);
    this.latest = version.split("\n")[0];
    this.releases = parseChangelog(changelog);
  },
  logout() {
    session.clear();
    this.session = null;
    navigate("/login");
  },
});

const initialThemeMode = readThemeMode();
Alpine.store("theme", {
  mode: initialThemeMode,
  resolved: applyTheme(initialThemeMode),
  options: THEME_OPTIONS,
  set(mode) {
    if (!THEME_MODES.includes(mode)) return;
    this.mode = mode;
    try {
      localStorage.setItem(THEME_KEY, mode);
    } catch {}
    this.resolved = applyTheme(mode);
  },
  sync() {
    this.resolved = applyTheme(this.mode);
  },
});

colorSchemeQuery.addEventListener("change", () => {
  const store = Alpine.store("theme");
  if (store.mode === "system") store.sync();
});

addEventListener("storage", (event) => {
  if (event.key !== THEME_KEY) return;
  const store = Alpine.store("theme");
  store.mode = readThemeMode();
  store.sync();
});

Alpine.store("toast", { items: [] });

Alpine.store("confirm", {
  open: false,
  title: "",
  text: "",
  ok: "",
  danger: true,
  resolve: null,
  done(result) {
    this.open = false;
    this.resolve(result);
  },
});

Alpine.store("lightbox", {
  open: false,
  images: [],
  index: 0,
  zoom: false,
  copied: false,
  _copyTimer: 0,
  get current() {
    return this.images[this.index] || null;
  },
  step(delta) {
    const next = this.index + delta;
    if (next < 0 || next >= this.images.length) return;
    this.index = next;
    this.zoom = false;
    this.copied = false;
    clearTimeout(this._copyTimer);
  },
  close() {
    this.open = false;
    this.zoom = false;
    this.copied = false;
    clearTimeout(this._copyTimer);
  },
  async copyPrompt() {
    const prompt = this.current?.prompt;
    if (!prompt) return;
    try {
      await writeClipboard(prompt);
      this.copied = true;
      clearTimeout(this._copyTimer);
      this._copyTimer = setTimeout(() => { this.copied = false; }, 1500);
    } catch (error) {
      toast(error.message);
    }
  },
});

Alpine.magic("time", () => fmtTime);
Alpine.magic("short", () => fmtShort);
Alpine.magic("num", () => fmtNumber);
Alpine.magic("bytes", () => fmtBytes);
Alpine.magic("duration", () => fmtDuration);
Alpine.magic("md", () => markdown);
Alpine.magic("copy", (el) => (text) => copyText(text, el));
Alpine.magic("go", () => navigate);

/** 切换页面：校验登录与角色后加载页面模板和脚本，渲染进主内容区。 */
function navigate(target, replace = false) {
  const app = Alpine.store("app");
  app.session = session.get();
  let path = target;
  const route = routes[path];
  if (!app.session) path = "/login";
  else if (!route || path === "/login" || (route.role && route.role !== app.session.role)) path = homeOf(app.session.role);
  history[replace || path !== target ? "replaceState" : "pushState"](null, "", path);
  app.path = path;
  const { page, bare = false } = routes[path];
  app.bare = bare;
  document.getElementById("view").innerHTML = document.getElementById(`page-${page}`).innerHTML;
  document.getElementById("view").scrollTop = 0;
}

document.addEventListener("click", (event) => {
  const link = event.target.closest("a[href^='/']");
  if (!link || link.target || link.hasAttribute("download") || event.metaKey || event.ctrlKey) return;
  event.preventDefault();
  navigate(link.getAttribute("href"));
});

addEventListener("popstate", () => location.pathname !== Alpine.store("app").path && navigate(location.pathname, true));

window.Alpine = Alpine;
Alpine.start();
fetch("/version").then((response) => response.json()).then((data) => Alpine.store("app").version = data.version);
navigate(location.pathname, true);

