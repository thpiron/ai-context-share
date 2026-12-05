// Builds the fetch command from the full link. The key (URL fragment) is only
// ever read here, in the browser; it is never sent to the server.
(() => {
  const hasKey = location.hash.startsWith("#AGE-SECRET-KEY-");
  document.getElementById(hasKey ? "has-key" : "no-key").hidden = false;
  if (hasKey) {
    const link = location.href.replace(/'/g, "");
    document.getElementById("fetch-cmd").textContent = "acs fetch '" + link + "'";
  }
})();
