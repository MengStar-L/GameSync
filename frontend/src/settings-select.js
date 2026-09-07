import { createCustomSelect } from "./custom-select.js";

export { moveSelectIndex, shouldOpenSelectUp } from "./custom-select.js";

export function createSelectField({
  h,
  icon,
  label,
  options,
  current,
  help,
  documentRef = document,
}) {
  const control = createCustomSelect({
    h,
    icon,
    label,
    options,
    value: current,
    documentRef,
  });
  const field = h(
    "div",
    { class: "field" },
    h("span", { class: "field-label" }, label),
    control.root,
    help ? h("span", { class: "field-help" }, help) : null,
  );

  return {
    field,
    get value() {
      return control.value;
    },
    destroy() {
      control.destroy();
    },
  };
}
