const SEARCH_PAGES = new Set(["library", "steam"]);

export function routeForSearchInput(currentPage, query) {
  const page = String(currentPage || "");
  if (!String(query || "")) return page;
  return SEARCH_PAGES.has(page) ? page : "library";
}
