// Contact card page. The name is in the URL fragment, which the browser never
// sends to the server; it is shown with textContent only.
(() => {
  const $ = (id) => document.getElementById(id);
  let name = "";
  try {
    name = decodeURIComponent(location.hash.slice(1)).replace(/[\u0000-\u001f\u007f-\u009f‪-‮⁦-⁩]/g, "").slice(0, 64);
  } catch {
    name = "";
  }
  $("add-cmd").textContent = "acs contacts add '" + location.href.replace(/'/g, "") + "'";
  if (name) {
    $("name").textContent = name;
    $("name-again").textContent = name;
    $("name-note").hidden = false;
  }
})();
