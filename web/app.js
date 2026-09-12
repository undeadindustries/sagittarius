(() => {
  const token = new URLSearchParams(location.search).get("token") || "";
  const headers = { "Content-Type": "application/json", "X-Sagittarius-Token": token };
  const chat = document.getElementById("chat");
  const input = document.getElementById("input");
  const status = document.getElementById("status");
  const confirmEl = document.getElementById("confirm");
  const sidebar = document.getElementById("sidebar");
  const sidebarTitle = document.getElementById("sidebar-title");
  const sidebarBody = document.getElementById("sidebar-body");
  const showThink = document.getElementById("show-think");
  const thumbs = [];
  let sessionId = "";

  async function rpc(method, params) {
    const res = await fetch("/rpc?token=" + encodeURIComponent(token), {
      method: "POST",
      headers,
      body: JSON.stringify({ method, params: params || {} }),
    });
    const body = await res.json();
    if (!res.ok) throw new Error(body.error || res.statusText);
    return body.result;
  }

  function add(cls, text) {
    const el = document.createElement("div");
    el.className = "msg " + cls;
    el.textContent = text || "";
    chat.appendChild(el);
    chat.scrollTop = chat.scrollHeight;
    return el;
  }

  let current = null;
  function onUpdate(up) {
    if (!up || !up.type) return;
    switch (up.type) {
      case "text":
        if (!current) current = add("assistant", "");
        current.textContent += up.text || "";
        break;
      case "reasoning":
        if (showThink.checked) add("think", up.text || "");
        break;
      case "tool_start":
        add("tool", (up.toolName || "tool") + " " + (up.text || ""));
        break;
      case "tool_result":
        add(up.isError ? "tool err" : "tool", up.text || "done");
        break;
      case "info":
        add("think", up.text || "");
        break;
      case "error":
        add("tool err", up.text || "error");
        break;
      case "done":
        current = null;
        break;
      case "status":
        status.textContent = [up.mode, up.right, up.detail].filter(Boolean).join(" · ");
        break;
      case "dialog":
        openPanel(up.text);
        break;
      default:
        break;
    }
  }

  const es = new EventSource("/events?token=" + encodeURIComponent(token));
  es.onmessage = (ev) => {
    try { onUpdate(JSON.parse(ev.data)); } catch (_) {}
  };
  es.onerror = () => { status.textContent = "disconnected"; };

  async function send() {
    const text = input.value.trim();
    const images = thumbs.splice(0, thumbs.length);
    renderThumbs();
    if (!text && !images.length) return;
    input.value = "";
    add("user", text || "(image)");
    const prompt = [];
    if (text) prompt.push({ type: "text", text });
    for (const img of images) prompt.push({ type: "image", mimeType: img.mime, data: img.data });
    try {
      await rpc("session/prompt", { sessionId, prompt });
    } catch (err) {
      add("tool err", String(err.message || err));
    }
  }

  document.getElementById("send").onclick = send;
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      send();
    }
  });
  document.getElementById("mode").onchange = async (e) => {
    try { await rpc("session/set_mode", { sessionId, mode: e.target.value }); } catch (err) { add("tool err", err.message); }
  };

  function fileToBlock(file) {
    return new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => {
        const raw = String(reader.result || "");
        const comma = raw.indexOf(",");
        resolve({ mime: file.type || "image/png", data: comma >= 0 ? raw.slice(comma + 1) : raw });
      };
      reader.onerror = reject;
      reader.readAsDataURL(file);
    });
  }
  function renderThumbs() {
    let box = document.querySelector(".thumbs");
    if (!box) {
      box = document.createElement("div");
      box.className = "thumbs";
      document.querySelector("footer").prepend(box);
    }
    box.innerHTML = "";
    for (const img of thumbs) {
      const el = document.createElement("img");
      el.src = "data:" + img.mime + ";base64," + img.data;
      box.appendChild(el);
    }
  }
  async function addFiles(files) {
    for (const f of files) {
      if (!String(f.type).startsWith("image/")) continue;
      thumbs.push(await fileToBlock(f));
    }
    renderThumbs();
  }
  document.getElementById("files").onchange = (e) => addFiles(e.target.files);
  document.addEventListener("paste", (e) => {
    if (e.clipboardData && e.clipboardData.files.length) addFiles(e.clipboardData.files);
  });
  document.getElementById("drop").addEventListener("dragover", (e) => e.preventDefault());
  document.getElementById("drop").addEventListener("drop", (e) => {
    e.preventDefault();
    addFiles(e.dataTransfer.files);
  });

  function showSidebar(title, html) {
    sidebar.hidden = false;
    sidebarTitle.textContent = title;
    sidebarBody.innerHTML = html;
  }
  async function openPanel(kind) {
    if (kind === "settings" || kind === "settingsdialog") {
      const res = await rpc("settings/list", { scope: "global" });
      const rows = (res && res.settings) || [];
      showSidebar("Settings", rows.map((r) => `<div><strong>${r.label || r.key}</strong> ${r.kind === "secret" ? (r.statusText || "configured") : (r.value || r.defaultValue || "")}</div>`).join(""));
      return;
    }
    if (kind === "tools") {
      const res = await rpc("tools/list", {});
      showSidebar("Tools", JSON.stringify(res, null, 2));
    }
  }
  document.getElementById("btn-settings").onclick = () => openPanel("settings");
  document.getElementById("btn-workspaces").onclick = async () => {
    const res = await rpc("workspace/list", {});
    const projects = (res && res.projects) || [];
    showSidebar("Workspaces", projects.map((p) => `<button data-root="${p.root}">${p.root}</button>`).join("<br>"));
    sidebarBody.querySelectorAll("button").forEach((b) => {
      b.onclick = async () => {
        const opened = await rpc("workspace/open", { path: b.dataset.root });
        sessionId = opened.sessionId || sessionId;
        status.textContent = opened.root || b.dataset.root;
      };
    });
  };
  document.getElementById("btn-sessions").onclick = async () => {
    const res = await rpc("session/list", {});
    const sessions = (res && res.sessions) || [];
    showSidebar("Sessions", sessions.map((s) => `${s.sessionId} ${s.title || ""} ${s.live ? "live" : ""}`).join("<br>"));
  };

  status.textContent = "ready";
})();
