// New-share page. Encryption runs in WebAssembly (the same Go code as the
// CLI): the key is made here and only ever leaves this tab inside the link's
// fragment, which browsers don't send to servers. Only ciphertext is uploaded.
(() => {
  const $ = (id) => document.getElementById(id);
  const form = $("new-share");
  if (!form || typeof Go === "undefined") return;
  const maxBytes = Number(form.dataset.maxBytes || 0);
  const status = (el, msg) => { el.hidden = !msg; el.textContent = msg || ""; };
  let sealer;

  function loadSealer() {
    if (!sealer) {
      sealer = (async () => {
        const go = new Go();
        const { instance } = await WebAssembly.instantiateStreaming(fetch("/wasm/decrypt.wasm"), go.importObject);
        go.run(instance); // registers globalThis.acsSeal, then idles
        if (typeof globalThis.acsSeal !== "function") throw new Error("the encryptor failed to start");
        return globalThis.acsSeal;
      })();
      sealer.catch(() => (sealer = undefined));
    }
    return sealer;
  }
  loadSealer().catch(() => {}); // warm up; errors are reported on submit

  // Choosing a file and typing text are alternatives.
  $("file").addEventListener("change", () => { if ($("file").files.length) $("text").value = ""; });
  $("text").addEventListener("input", () => { if ($("text").value) $("file").value = ""; });

  let created; // {id, token}

  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const btn = $("create");
    btn.disabled = true;
    try {
      let data, type, name = "";
      const file = $("file").files[0];
      if (file) {
        data = new Uint8Array(await file.arrayBuffer());
        type = file.type || "application/octet-stream";
        name = file.name.replace(/[\u0000-\u001f\u007f\/\\:]/g, "_");
        if (name === "." || name === "..") name = "";
      } else if ($("text").value.trim()) {
        data = new TextEncoder().encode($("text").value);
        type = "text/plain; charset=utf-8";
      } else {
        throw new Error("Type or paste something, or choose a file.");
      }
      if (maxBytes && data.length > maxBytes) {
        throw new Error("That's too big for this server: " + data.length.toLocaleString() + " bytes, and the limit is about " + maxBytes.toLocaleString() + ".");
      }
      status($("status"), "Encrypting…");
      const seal = await loadSealer();
      const out = seal(data, type, name);
      if (out.error) throw new Error("Couldn't encrypt: " + out.error);
      status($("status"), "Uploading the encrypted version…");
      const res = await fetch("/v1/shares", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ ciphertext: out.ciphertext, ttl_seconds: Number($("ttl").value), burn_after_read: $("burn").checked }),
      });
      const body = await res.json().catch(() => ({}));
      if (res.status === 429) throw new Error("Too many shares from your network right now. Wait " + (res.headers.get("Retry-After") || "a few") + " seconds and try again.");
      if (res.status === 413) throw new Error("That's too big for this server.");
      if (!res.ok) throw new Error("The server refused it: " + (body.error || res.status) + ".");
      created = { id: body.id, token: body.delete_token };
      const link = location.origin + "/s/" + body.id + "#" + out.key;
      $("link").textContent = link;
      $("agent-prompt").textContent = "Fetch this shared context and tell me what it says before doing anything: " + link;
      const when = new Date(body.expires_at).toLocaleString();
      $("expires").textContent = $("burn").checked ? "after it's opened once, or on " + when : "on " + when;
      form.reset();
      status($("status"), "");
      $("compose").hidden = true;
      $("done").hidden = false;
      $("done").scrollIntoView();
    } catch (err) {
      status($("status"), err.message);
    } finally {
      btn.disabled = false;
    }
  });

  $("delete").addEventListener("click", async () => {
    if (!created) return;
    const b = $("delete");
    b.disabled = true;
    try {
      const res = await fetch("/v1/shares/" + encodeURIComponent(created.id), { method: "DELETE", headers: { "X-Delete-Token": created.token } });
      if (!res.ok && res.status !== 404) throw new Error("The server answered " + res.status + ".");
      status($("delete-status"), "Deleted. The link no longer works.");
      b.hidden = true;
      created = undefined;
    } catch (err) {
      status($("delete-status"), "Couldn't delete it: " + err.message);
      b.disabled = false;
    }
  });
})();
