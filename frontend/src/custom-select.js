let selectSequence = 0;
let closeActiveSelect = null;

const VIEWPORT_GAP = 8;
const MENU_GAP = 5;

function normalizeOptions(options) {
  return (Array.isArray(options) ? options : []).map((option) => {
    const [value, label] = Array.isArray(option)
      ? option
      : [option?.value, option?.label];
    return {
      value: String(value ?? ""),
      label: String(label ?? ""),
    };
  });
}

export function moveSelectIndex(key, current, count) {
  if (count <= 0) return -1;
  if (key === "ArrowDown") return (current + 1 + count) % count;
  if (key === "ArrowUp") return (current - 1 + count) % count;
  if (key === "Home") return 0;
  if (key === "End") return count - 1;
  return current;
}

export function shouldOpenSelectUp(triggerRect, menuHeight, viewportHeight, gap = MENU_GAP) {
  const spaceBelow = viewportHeight - triggerRect.bottom - gap;
  const spaceAbove = triggerRect.top - gap;
  return menuHeight > spaceBelow && spaceAbove > spaceBelow;
}

export function reconcileSelectValue(options, requested, fallback = "") {
  const normalized = normalizeOptions(options);
  const requestedValue = String(requested ?? "");
  if (normalized.some((option) => option.value === requestedValue)) return requestedValue;

  const fallbackValue = String(fallback ?? "");
  return normalized.some((option) => option.value === fallbackValue) ? fallbackValue : "";
}

export function createCustomSelect({
  h,
  icon,
  label,
  options = [],
  value = "",
  placeholder = "",
  disabled = false,
  onChange,
  documentRef = document,
}) {
  const id = `custom-select-${++selectSequence}`;
  const windowRef = documentRef.defaultView;
  const portalHost = documentRef.getElementById("layer-menu") || documentRef.body;
  let normalized = normalizeOptions(options);
  let placeholderText = String(placeholder || "");
  let selectedValue = reconcileSelectValue(
    normalized,
    value,
    placeholderText ? "" : normalized[0]?.value || "",
  );
  let activeIndex = normalized.findIndex((option) => option.value === selectedValue);
  let optionElements = [];
  let opened = false;
  let disabledState = Boolean(disabled);
  let invalidState = false;
  let invalidDescription = "";
  let destroyed = false;

  const valueElement = h("span", { class: "custom-select-value" });
  const menu = h("div", {
    class: "custom-select-menu",
    id: `${id}-listbox`,
    role: "listbox",
    hidden: true,
  });
  const trigger = h(
    "button",
    {
      class: "custom-select-trigger",
      type: "button",
      role: "combobox",
      "aria-label": label,
      "aria-haspopup": "listbox",
      "aria-expanded": "false",
      "aria-controls": `${id}-listbox`,
    },
    valueElement,
    h("span", { class: "custom-select-chevron", html: icon("chevronDown") }),
  );
  const root = h("div", { class: "custom-select" }, trigger);
  portalHost?.append(menu);

  function selectedIndex() {
    return normalized.findIndex((option) => option.value === selectedValue);
  }

  function renderOptions() {
    menu.replaceChildren();
    optionElements = normalized.map((option, index) => {
      const optionElement = h(
        "button",
        {
          class: "custom-select-option",
          id: `${id}-option-${index}`,
          type: "button",
          role: "option",
          tabindex: "-1",
          onClick: () => commit(index),
          onPointermove: () => {
            if (!opened || activeIndex === index) return;
            activeIndex = index;
            syncVisualState();
          },
        },
        h("span", { class: "custom-select-option-label" }, option.label),
        h("span", { class: "custom-select-check", html: icon("check") }),
      );
      menu.append(optionElement);
      return optionElement;
    });
  }

  function syncVisualState() {
    const currentIndex = selectedIndex();
    valueElement.textContent = normalized[currentIndex]?.label || placeholderText;
    valueElement.classList.toggle("is-placeholder", currentIndex < 0);
    root.classList.toggle("is-disabled", disabledState);
    root.classList.toggle("is-invalid", invalidState);
    trigger.disabled = disabledState;
    trigger.setAttribute("aria-disabled", String(disabledState));
    trigger.setAttribute("aria-invalid", String(invalidState));
    if (invalidState && invalidDescription) trigger.setAttribute("aria-describedby", invalidDescription);
    else trigger.removeAttribute("aria-describedby");

    optionElements.forEach((optionElement, index) => {
      optionElement.classList.toggle("active", opened && index === activeIndex);
      optionElement.setAttribute("aria-selected", String(index === currentIndex));
    });
    if (opened && optionElements[activeIndex]) {
      trigger.setAttribute("aria-activedescendant", optionElements[activeIndex].id);
      optionElements[activeIndex].scrollIntoView({ block: "nearest" });
    } else {
      trigger.removeAttribute("aria-activedescendant");
    }
  }

  function positionMenu() {
    if (!opened || destroyed) return;
    const triggerRect = trigger.getBoundingClientRect();
    const viewportWidth = windowRef?.innerWidth || documentRef.documentElement?.clientWidth || 0;
    const viewportHeight = windowRef?.innerHeight || documentRef.documentElement?.clientHeight || 0;
    menu.style.minWidth = `${Math.max(triggerRect.width, 0)}px`;
    menu.style.maxWidth = `${Math.max(viewportWidth - VIEWPORT_GAP * 2, 0)}px`;
    const menuRect = menu.getBoundingClientRect();
    const openUp = shouldOpenSelectUp(triggerRect, menuRect.height, viewportHeight);
    const unclampedLeft = triggerRect.left;
    const maxLeft = Math.max(VIEWPORT_GAP, viewportWidth - menuRect.width - VIEWPORT_GAP);
    const left = Math.min(Math.max(unclampedLeft, VIEWPORT_GAP), maxLeft);
    const unclampedTop = openUp
      ? triggerRect.top - menuRect.height - MENU_GAP
      : triggerRect.bottom + MENU_GAP;
    const maxTop = Math.max(VIEWPORT_GAP, viewportHeight - menuRect.height - VIEWPORT_GAP);
    const top = Math.min(Math.max(unclampedTop, VIEWPORT_GAP), maxTop);

    root.classList.toggle("open-up", openUp);
    menu.dataset.side = openUp ? "top" : "bottom";
    menu.style.left = `${left}px`;
    menu.style.top = `${top}px`;
  }

  function addOpenListeners() {
    documentRef.addEventListener("pointerdown", onDocumentPointerDown);
    documentRef.addEventListener("scroll", positionMenu, true);
    windowRef?.addEventListener("resize", positionMenu);
  }

  function removeOpenListeners() {
    documentRef.removeEventListener("pointerdown", onDocumentPointerDown);
    documentRef.removeEventListener("scroll", positionMenu, true);
    windowRef?.removeEventListener("resize", positionMenu);
  }

  function close({ focus = false } = {}) {
    if (!opened) return;
    opened = false;
    menu.hidden = true;
    menu.style.visibility = "";
    root.classList.remove("open-up");
    trigger.setAttribute("aria-expanded", "false");
    removeOpenListeners();
    if (closeActiveSelect === close) closeActiveSelect = null;
    syncVisualState();
    if (focus && !destroyed) trigger.focus();
  }

  function open() {
    if (opened || destroyed || disabledState || normalized.length === 0) return;
    closeActiveSelect?.();
    opened = true;
    closeActiveSelect = close;
    activeIndex = Math.max(0, selectedIndex());
    menu.style.visibility = "hidden";
    menu.hidden = false;
    trigger.setAttribute("aria-expanded", "true");
    addOpenListeners();
    syncVisualState();
    positionMenu();
    menu.style.visibility = "";
  }

  function commit(index) {
    if (!normalized[index] || destroyed) return;
    selectedValue = normalized[index].value;
    activeIndex = index;
    close({ focus: true });
    syncVisualState();
    onChange?.(selectedValue);
  }

  function onKeyDown(event) {
    if (["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) {
      event.preventDefault();
      if (!opened) {
        open();
        if (!opened) return;
        if (selectedIndex() < 0) {
          activeIndex = event.key === "ArrowUp" || event.key === "End" ? normalized.length - 1 : 0;
          syncVisualState();
          return;
        }
      }
      activeIndex = moveSelectIndex(event.key, activeIndex, normalized.length);
      syncVisualState();
      return;
    }
    if (event.key === "Enter" || event.key === " ") {
      event.preventDefault();
      if (opened) commit(activeIndex);
      else open();
      return;
    }
    if (event.key === "Tab" && opened) {
      close();
      return;
    }
    if (event.key === "Escape" && opened) {
      event.preventDefault();
      event.stopPropagation();
      close({ focus: true });
    }
  }

  function onTriggerClick() {
    if (opened) close();
    else open();
  }

  function onDocumentPointerDown(event) {
    if (opened && !root.contains(event.target) && !menu.contains(event.target)) close();
  }

  trigger.addEventListener("click", onTriggerClick);
  trigger.addEventListener("keydown", onKeyDown);
  renderOptions();
  syncVisualState();

  return {
    root,
    trigger,
    get value() {
      return selectedValue;
    },
    setValue(nextValue, { emit = false } = {}) {
      if (destroyed) return;
      selectedValue = reconcileSelectValue(
        normalized,
        nextValue,
        placeholderText ? "" : normalized[0]?.value || "",
      );
      activeIndex = selectedIndex();
      syncVisualState();
      if (opened) positionMenu();
      if (emit) onChange?.(selectedValue);
    },
    setOptions(nextOptions, update = {}) {
      if (destroyed) return;
      const requestedValue = Object.hasOwn(update, "value") ? update.value : selectedValue;
      if (Object.hasOwn(update, "placeholder")) placeholderText = String(update.placeholder || "");
      normalized = normalizeOptions(nextOptions);
      selectedValue = reconcileSelectValue(
        normalized,
        requestedValue,
        placeholderText ? "" : normalized[0]?.value || "",
      );
      activeIndex = selectedIndex();
      if (normalized.length === 0) close();
      renderOptions();
      syncVisualState();
      if (opened) positionMenu();
    },
    setDisabled(nextDisabled) {
      if (destroyed) return;
      disabledState = Boolean(nextDisabled);
      if (disabledState) close();
      syncVisualState();
    },
    setInvalid(invalid, describedBy = "") {
      if (destroyed) return;
      invalidState = Boolean(invalid);
      invalidDescription = invalidState ? String(describedBy || "") : "";
      syncVisualState();
    },
    destroy() {
      if (destroyed) return;
      close();
      destroyed = true;
      trigger.removeEventListener("click", onTriggerClick);
      trigger.removeEventListener("keydown", onKeyDown);
      removeOpenListeners();
      if (closeActiveSelect === close) closeActiveSelect = null;
      menu.remove();
    },
  };
}
