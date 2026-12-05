// Copy buttons for code blocks.
document.addEventListener("click", async (e) => {
  const btn = e.target.closest("button.copy");
  if (!btn) return;
  const code = btn.parentElement.querySelector("code");
  try {
    await navigator.clipboard.writeText(code.textContent);
    btn.textContent = "Copied";
  } catch {
    btn.textContent = "Select & copy";
  }
  setTimeout(() => (btn.textContent = "Copy"), 1500);
});
