import test from "node:test";
import assert from "node:assert/strict";

import {
  createCustomSelect,
  moveSelectIndex,
  reconcileSelectValue,
  shouldOpenSelectUp,
} from "./custom-select.js";

class TestElement extends EventTarget {
  constructor(tag) {
    super();
    this.tag = tag;
    this.attributes = new Map();
    this.children = [];
    this.classList = { remove() {}, toggle() {} };
    this.dataset = {};
    this.style = {};
    this.hidden = false;
    this.parentElement = null;
  }

  append(...children) {
    for (const child of children) {
      this.children.push(child);
      if (child instanceof TestElement) child.parentElement = this;
    }
  }

  replaceChildren(...children) {
    this.children = [];
    this.append(...children);
  }

  setAttribute(name, value) {
    this.attributes.set(name, String(value));
    if (name === "id") this.id = String(value);
    if (name === "hidden") this.hidden = true;
  }

  getAttribute(name) {
    return this.attributes.get(name) ?? null;
  }

  removeAttribute(name) {
    this.attributes.delete(name);
  }

  getBoundingClientRect() {
    if (this.tag === "button") {
      return { left: 20, top: 20, bottom: 56, width: 160, height: 36 };
    }
    return { left: 0, top: 0, bottom: 72, width: 160, height: 72 };
  }

  scrollIntoView() {}

  remove() {
    if (!this.parentElement) return;
    this.parentElement.children = this.parentElement.children.filter((child) => child !== this);
    this.parentElement = null;
  }
}

function createTestDOM() {
  const documentRef = new EventTarget();
  documentRef.defaultView = new EventTarget();
  documentRef.defaultView.innerWidth = 1024;
  documentRef.defaultView.innerHeight = 768;
  documentRef.documentElement = { clientWidth: 1024, clientHeight: 768 };
  documentRef.body = new TestElement("body");
  const portal = new TestElement("div");
  documentRef.getElementById = (id) => (id === "layer-menu" ? portal : null);

  const h = (tag, attrs = {}, ...children) => {
    const element = new TestElement(tag);
    for (const [key, value] of Object.entries(attrs)) {
      if (value == null || value === false) continue;
      if (key === "class") element.className = String(value);
      else if (key === "dataset") Object.assign(element.dataset, value);
      else if (key === "style") Object.assign(element.style, value);
      else if (key === "html") element.innerHTML = value;
      else if (key.startsWith("on") && typeof value === "function") {
        element.addEventListener(key.slice(2).toLowerCase(), value);
      } else element.setAttribute(key, value === true ? "" : value);
    }
    element.append(...children.flat(Infinity).filter((child) => child != null && child !== false));
    return element;
  };

  return { documentRef, h, portal };
}

test("dynamic options preserve a known value and clear an unknown value", () => {
  const options = [
    ["a", "A"],
    ["b", "B"],
  ];

  assert.equal(reconcileSelectValue(options, "b"), "b");
  assert.equal(reconcileSelectValue(options, "missing"), "");
  assert.equal(reconcileSelectValue(options, "", "a"), "a");
  assert.equal(
    reconcileSelectValue(
      [
        { value: "a", label: "A" },
        { value: "b", label: "B" },
      ],
      "b",
    ),
    "b",
  );
});

test("custom select wraps arrows and handles bounds", () => {
  assert.equal(moveSelectIndex("ArrowDown", 2, 3), 0);
  assert.equal(moveSelectIndex("ArrowUp", 0, 3), 2);
  assert.equal(moveSelectIndex("Home", 2, 3), 0);
  assert.equal(moveSelectIndex("End", 0, 3), 2);
  assert.equal(moveSelectIndex("Tab", 1, 3), 1);
  assert.equal(moveSelectIndex("ArrowDown", 0, 0), -1);
});

test("custom select opens upward only when the lower viewport would clip it", () => {
  const triggerRect = { top: 660, bottom: 696 };

  assert.equal(shouldOpenSelectUp(triggerRect, 150, 844), true);
  assert.equal(shouldOpenSelectUp({ top: 200, bottom: 236 }, 150, 844), false);
  assert.equal(shouldOpenSelectUp({ top: 50, bottom: 86 }, 800, 844), false);
});

test("Tab closes an open portal menu without blocking native focus movement", () => {
  const { documentRef, h, portal } = createTestDOM();
  const select = createCustomSelect({
    documentRef,
    h,
    icon: () => "",
    label: "排序",
    options: [["name", "按名称"]],
  });
  const menu = portal.children[0];

  select.trigger.dispatchEvent(new Event("click"));
  assert.equal(menu.hidden, false);
  assert.equal(select.trigger.getAttribute("aria-expanded"), "true");

  const tabEvent = new Event("keydown", { bubbles: true, cancelable: true });
  Object.defineProperty(tabEvent, "key", { value: "Tab" });
  select.trigger.dispatchEvent(tabEvent);

  assert.equal(menu.hidden, true);
  assert.equal(select.trigger.getAttribute("aria-expanded"), "false");
  assert.equal(tabEvent.defaultPrevented, false);
  select.destroy();
});
