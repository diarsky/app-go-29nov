"use strict";

(() => {
  const loginView = document.querySelector("#login-view");
  const dashboardView = document.querySelector("#dashboard-view");
  const loginForm = document.querySelector("#login-form");
  const loginError = document.querySelector("#login-error");
  const apiKeyInput = document.querySelector("#api-key");
  const toast = document.querySelector("#toast");
  let csrfToken = "";
  let toastTimer;
  let pollingTimer;

  const testRoutes = {
    health: { method: "GET", path: "/dashboard/api/health", label: "GET /health" },
    status: { method: "GET", path: "/dashboard/api/status", label: "GET /api/v1/status" },
    qr: { method: "GET", path: "/dashboard/api/auth/qr", label: "GET /api/v1/auth/qr" },
    send: { method: "POST", path: "/dashboard/api/messages/send", label: "POST /api/v1/messages/send", body: true },
    logout: { method: "POST", path: "/dashboard/api/auth/logout", label: "POST /api/v1/auth/logout", destructive: true }
  };

  function showLogin() {
    csrfToken = "";
    window.clearInterval(pollingTimer);
    loginView.hidden = false;
    dashboardView.hidden = true;
    apiKeyInput.focus();
  }

  function showDashboard() {
    loginView.hidden = true;
    dashboardView.hidden = false;
    refreshOverview();
    window.clearInterval(pollingTimer);
    pollingTimer = window.setInterval(refreshOverview, 5000);
  }

  function notify(message) {
    toast.textContent = message;
    toast.hidden = false;
    window.clearTimeout(toastTimer);
    toastTimer = window.setTimeout(() => { toast.hidden = true; }, 3200);
  }

  async function request(path, options = {}) {
    const method = options.method || "GET";
    const headers = new Headers(options.headers || {});
    if (method !== "GET" && csrfToken) headers.set("X-CSRF-Token", csrfToken);
    if (options.body !== undefined) headers.set("Content-Type", "application/json");
    const response = await fetch(path, {
      ...options,
      method,
      headers,
      credentials: "same-origin",
      cache: "no-store"
    });
    const raw = await response.text();
    let data;
    try { data = raw ? JSON.parse(raw) : null; } catch { data = { message: raw }; }
    if (response.status === 401 && path !== "/dashboard/session") showLogin();
    return { response, data, raw };
  }

  async function initializeSession() {
    try {
      const { response, data } = await request("/dashboard/session");
      if (!response.ok || !data?.csrf_token) {
        showLogin();
        return;
      }
      csrfToken = data.csrf_token;
      showDashboard();
    } catch {
      showLogin();
      loginError.textContent = "Could not reach the gateway. Check the service and try again.";
    }
  }

  loginForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    loginError.textContent = "";
    const button = loginForm.querySelector("button");
    button.disabled = true;
    try {
      const { response, data } = await request("/dashboard/session", {
        method: "POST",
        body: JSON.stringify({ api_key: apiKeyInput.value })
      });
      apiKeyInput.value = "";
      if (!response.ok) {
        loginError.textContent = data?.error || "Sign-in failed.";
        return;
      }
      csrfToken = data.csrf_token;
      showDashboard();
    } catch {
      loginError.textContent = "Could not reach the gateway. Check the service and try again.";
    } finally {
      button.disabled = false;
    }
  });

  async function signOut() {
    try { await request("/dashboard/session/logout", { method: "POST" }); } catch { /* Clear local state either way. */ }
    showLogin();
    notify("Signed out.");
  }

  document.querySelector("#session-logout").addEventListener("click", signOut);

  function setStatus(status) {
    const pill = document.querySelector("#connection-pill");
    const label = document.querySelector("#connection-label");
    pill.className = `status-pill status-${status}`;
    label.textContent = status.replace("_", " ");
    label.textContent = label.textContent.replace(/\b\w/g, (letter) => letter.toUpperCase());
  }

  function formatUptime(seconds) {
    const value = Math.max(0, Number(seconds) || 0);
    const days = Math.floor(value / 86400);
    const hours = Math.floor((value % 86400) / 3600);
    const minutes = Math.floor((value % 3600) / 60);
    const parts = [];
    if (days) parts.push(`${days}d`);
    if (hours || days) parts.push(`${hours}h`);
    parts.push(`${minutes}m`);
    return parts.join(" ");
  }

  async function refreshOverview() {
    try {
      const [statusResult, healthResult] = await Promise.all([
        request("/dashboard/api/status"),
        request("/dashboard/api/health")
      ]);
      if (!statusResult.response.ok || !healthResult.response.ok) {
        document.querySelector("#overview-error").textContent =
          statusResult.data?.error || healthResult.data?.error || "Status could not be loaded.";
        return;
      }
      const status = statusResult.data;
      setStatus(status.status);
      document.querySelector("#status-value").textContent = status.status.replace("_", " ");
      document.querySelector("#phone-value").textContent = status.phone_number || "Not paired";
      document.querySelector("#uptime-value").textContent = formatUptime(status.uptime_seconds);
      document.querySelector("#health-value").textContent = healthResult.data.wa_connected ? "Connected" : "Available";
      document.querySelector("#last-updated").textContent = `Updated ${new Date().toLocaleTimeString()}`;
      document.querySelector("#overview-error").textContent = "";
      await refreshQR(status.status);
    } catch {
      document.querySelector("#overview-error").textContent = "Could not reach the gateway.";
    }
  }

  async function refreshQR(status) {
    const empty = document.querySelector("#qr-empty");
    const content = document.querySelector("#qr-content");
    if (status !== "qr_pending") {
      content.hidden = true;
      empty.hidden = false;
      return;
    }
    const { response, data } = await request("/dashboard/api/auth/qr");
    if (!response.ok) {
      content.hidden = true;
      empty.hidden = false;
      return;
    }
    document.querySelector("#qr-image").src = `data:image/png;base64,${data.qr_base64_png}`;
    document.querySelector("#qr-string").textContent = data.qr_string;
    empty.hidden = true;
    content.hidden = false;
  }

  document.querySelector("#refresh-button").addEventListener("click", refreshOverview);
  document.querySelector("#copy-qr").addEventListener("click", async () => {
    const value = document.querySelector("#qr-string").textContent;
    try {
      await navigator.clipboard.writeText(value);
      notify("Pairing string copied.");
    } catch {
      notify("Clipboard access is unavailable in this browser.");
    }
  });

  document.querySelector("#message-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    const recipient = document.querySelector("#recipient").value.trim();
    const text = document.querySelector("#message-text").value;
    const result = document.querySelector("#message-result");
    if (!window.confirm(`Send this message to ${recipient}?`)) return;
    const button = document.querySelector("#send-button");
    button.disabled = true;
    result.textContent = "Sending…";
    result.className = "form-result";
    try {
      const { response, data } = await request("/dashboard/api/messages/send", {
        method: "POST",
        body: JSON.stringify({ to: recipient, text })
      });
      result.textContent = response.ok ? "Message sent." : (data?.error || "Message could not be sent.");
      result.classList.add(response.ok ? "success" : "error");
      if (response.ok) document.querySelector("#message-text").value = "";
    } catch {
      result.textContent = "Could not reach the gateway.";
      result.classList.add("error");
    } finally {
      button.disabled = false;
    }
  });

  const routeSelect = document.querySelector("#api-test-route");
  const apiBodyField = document.querySelector("#api-body-field");
  routeSelect.addEventListener("change", () => {
    apiBodyField.hidden = !testRoutes[routeSelect.value].body;
  });
  apiBodyField.hidden = !testRoutes[routeSelect.value].body;

  document.querySelector("#api-test-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    const route = testRoutes[routeSelect.value];
    if (route.destructive && !window.confirm("This will log out the WhatsApp linked device and delete its saved session. Continue?")) return;
    let body;
    if (route.body) {
      try {
        body = JSON.stringify(JSON.parse(document.querySelector("#api-test-body").value));
      } catch {
        document.querySelector("#api-response-meta").textContent = "Invalid JSON";
        document.querySelector("#api-response").textContent = "Request body must be valid JSON.";
        return;
      }
    }
    const runButton = document.querySelector("#run-api-test");
    const output = document.querySelector("#api-response");
    const metadata = document.querySelector("#api-response-meta");
    runButton.disabled = true;
    output.textContent = "Waiting for response…";
    metadata.textContent = `${route.method} ${route.label}`;
    const started = performance.now();
    try {
      const { response, data, raw } = await request(route.path, { method: route.method, body });
      const elapsed = Math.round(performance.now() - started);
      metadata.textContent = `HTTP ${response.status} · ${elapsed} ms · ${route.label}`;
      output.textContent = JSON.stringify(data ?? raw, null, 2);
      if (route.destructive && response.ok) notify("WhatsApp device logged out.");
    } catch {
      metadata.textContent = `${route.label} · network error`;
      output.textContent = "Could not reach the gateway.";
    } finally {
      runButton.disabled = false;
    }
  });

  document.querySelector("#whatsapp-logout").addEventListener("click", async () => {
    if (!window.confirm("Log out this WhatsApp device and delete its saved Redis session? You will need to scan a new QR code to reconnect.")) return;
    const button = document.querySelector("#whatsapp-logout");
    button.disabled = true;
    try {
      const { response, data } = await request("/dashboard/api/auth/logout", { method: "POST" });
      notify(response.ok ? "WhatsApp logout requested." : (data?.error || "Logout failed."));
      if (response.ok) refreshOverview();
    } catch {
      notify("Could not reach the gateway.");
    } finally {
      button.disabled = false;
    }
  });

  document.querySelectorAll(".nav-link").forEach((link) => {
    link.addEventListener("click", () => {
      document.querySelectorAll(".nav-link").forEach((item) => item.classList.remove("active"));
      link.classList.add("active");
    });
  });

  initializeSession();
})();
