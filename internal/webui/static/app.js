(() => {
  // Strip ?token=... from address bar once HttpOnly session cookie is set.
  if (window.location.search.includes("token=")) {
    window.history.replaceState({}, document.title, "/");
  }

  let appState = null;
  let selectedMode = "all";
  let pendingCookieFilename = "粘贴内容";

  const $ = (id) => document.getElementById(id);

  const urlInput = $("urlInput");
  const urlCounter = $("urlCounter");
  const logStream = $("logStream");
  const progressPanel = $("progressPanel");
  const progressTitle = $("progressTitle");
  const progressStats = $("progressStats");
  const progressFill = $("progressFill");
  const progressSub = $("progressSub");
  const historyList = $("historyList");

  function countValidURLs(text) {
    return text
      .split(/\r?\n/)
      .map((l) => l.trim())
      .filter((l) => l.length > 0 && !l.startsWith("#")).length;
  }

  function updateURLCounter() {
    const n = countValidURLs(urlInput.value);
    urlCounter.textContent = `${n} 个链接`;
  }

  function appendLog(level, text, ts) {
    const row = document.createElement("div");
    const safeLevel = ["info", "ok", "warn", "error"].includes(level) ? level : "info";
    row.className = `log-line log-${safeLevel}`;
    const timeSpan = document.createElement("span");
    timeSpan.className = "log-ts";
    timeSpan.textContent = `[${ts || new Date().toTimeString().slice(0, 8)}]`;
    const msgSpan = document.createElement("span");
    msgSpan.textContent = text;
    row.appendChild(timeSpan);
    row.appendChild(msgSpan);
    logStream.appendChild(row);
    while (logStream.children.length > 600) {
      logStream.removeChild(logStream.firstChild);
    }
    logStream.scrollTop = logStream.scrollHeight;
  }

  async function apiPost(path, body = {}) {
    const resp = await fetch(path, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "X-Bili-CSRF": "1",
      },
      body: JSON.stringify(body),
    });
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      throw new Error(data.error || `请求失败 (HTTP ${resp.status})`);
    }
    return data;
  }

  function syncActiveOutputDirBar() {
    if (!appState) return;
    const isAudioOnly = selectedMode === "a";
    const labelEl = $("activeOutputDirLabel");
    const pathEl = $("activeOutputDirPath");
    const dirPath = isAudioOnly ? appState.audioDir : appState.videoDir;
    labelEl.textContent = isAudioOnly ? "音频保存目录" : "视频保存目录";
    pathEl.textContent = dirPath || "";
    pathEl.title = dirPath || "";
    $("dirSummaryHint").textContent = dirPath || "";
  }

  function setActiveModeUI(mode) {
    selectedMode = mode;
    document.querySelectorAll(".mode-card").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.mode === mode);
    });
    syncActiveOutputDirBar();
  }

  function renderStageStepper(stageIdx, running) {
    document.querySelectorAll("#stageStepper .stage-step").forEach((el) => {
      const idx = Number(el.dataset.stageIdx || 0);
      el.classList.remove("active", "done");
      if (!running || !stageIdx) {
        return;
      }
      if (idx < stageIdx) {
        el.classList.add("done");
      } else if (idx === stageIdx) {
        el.classList.add("active");
      }
    });
  }

  function renderJobMetrics(job) {
    const pct = Number(job.percent || 0);
    const stg = job.stageLabel ? ` · ${job.stageLabel}` : "";
    progressTitle.textContent = `正在处理 (${job.current}/${job.total})${stg}`;
    const meta = [`${pct.toFixed(1)}%`];
    if (job.transferred) meta.push(job.transferred);
    if (job.speed) meta.push(job.speed);
    if (job.eta) meta.push(`剩余 ${job.eta}`);
    progressStats.textContent = meta.join(" · ");
    progressFill.style.width = `${Math.min(100, Math.max(0, pct))}%`;
    const subParts = [];
    if (job.cdnHost) {
      subParts.push(`CDN: ${job.cdnHost}` + (job.streams ? ` (${job.streams} 并发流)` : ""));
    }
    if (job.currentUrl || job.url) {
      subParts.push(job.currentUrl || job.url);
    }
    progressSub.textContent = subParts.join(" · ");
    renderStageStepper(Number(job.stageIndex || 0), true);
  }

  function renderState(st) {
    if (!st) return;
    const firstLoad = !appState;
    appState = st;

    $("versionBadge").textContent = `v${st.version}`;
    if (firstLoad && st.mode) {
      setActiveModeUI(st.mode);
    }

    // Cookie pill
    const cDot = $("cookieDot");
    cDot.className = "dot " + (st.cookie.checking ? "warn" : st.cookie.ready ? "ok" : "err");
    $("cookieStatusText").textContent = st.cookie.statusText || (st.cookie.ready ? "Cookie 就绪" : "未配置 Cookie");

    // Toolchain pill
    const tDot = $("toolchainDot");
    const ffOK = st.toolchain && st.toolchain.ffmpegReady;
    if (ffOK) {
      tDot.className = "dot ok";
      $("toolchainStatusText").textContent = "原生 Go 多流引擎 · ffmpeg 就绪";
    } else {
      tDot.className = "dot warn";
      $("toolchainStatusText").textContent = "原生 Go 多流引擎（ffmpeg 按需下载）";
    }

    // Job controls
    const running = st.job && st.job.running;
    $("btnStartDownload").disabled = running;
    $("btnUpdateDeps").disabled = running;
    $("btnPickOutputDir").disabled = running;
    $("btnCancelDownload").classList.toggle("hidden", !(running && st.job.kind === "download"));
    progressPanel.classList.toggle("running", Boolean(running));

    if (running) {
      if (st.job.kind === "toolchain") {
        progressTitle.textContent = "正在更新托管 ffmpeg 组件...";
        progressStats.textContent = "请稍候";
        progressFill.style.width = "100%";
        progressSub.textContent = "正在校验 SHA-256 并安装至本地托管目录";
        renderStageStepper(0, false);
      } else {
        renderJobMetrics(st.job);
      }
    } else {
      progressTitle.textContent = "空闲就绪";
      progressStats.textContent = "100%";
      progressFill.style.width = "0%";
      progressSub.textContent = `当前保存目录: ${selectedMode === "a" ? st.audioDir : st.videoDir}`;
      renderStageStepper(0, false);
    }

    syncActiveOutputDirBar();

    // History list
    historyList.innerHTML = "";
    if (!st.history || st.history.length === 0) {
      const empty = document.createElement("div");
      empty.className = "empty-state";
      empty.textContent = "暂无下载记录";
      historyList.appendChild(empty);
    } else {
      st.history.slice(0, 12).forEach((item) => {
        const row = document.createElement("div");
        row.className = "history-item";
        const main = document.createElement("div");
        main.className = "history-main";
        const pathDiv = document.createElement("div");
        pathDiv.className = "history-path";
        pathDiv.textContent = item.outputPath || item.url;
        pathDiv.title = item.outputPath || item.url;
        const metaDiv = document.createElement("div");
        metaDiv.className = "history-meta";
        metaDiv.textContent = `${item.time} · 模式: ${item.mode} · ${item.url}`;
        main.appendChild(pathDiv);
        main.appendChild(metaDiv);

        const badge = document.createElement("span");
        badge.className = item.success ? "badge-ok" : "badge-err";
        badge.textContent = item.success ? "完成" : "失败";

        row.appendChild(main);
        row.appendChild(badge);
        historyList.appendChild(row);
      });
    }
  }

  function openModal(id) {
    $(id).classList.remove("hidden");
  }

  function closeModal(id) {
    $(id).classList.add("hidden");
  }

  // Mode selector clicks
  document.querySelectorAll(".mode-card").forEach((btn) => {
    btn.addEventListener("click", () => setActiveModeUI(btn.dataset.mode));
  });

  urlInput.addEventListener("input", updateURLCounter);

  // Batch .txt file import into URL textarea
  $("batchFileInput").addEventListener("change", async (e) => {
    const file = e.target.files && e.target.files[0];
    if (!file) return;
    const text = await file.text();
    urlInput.value = (urlInput.value.trim() ? urlInput.value.trim() + "\n" : "") + text.trim();
    updateURLCounter();
    appendLog("info", `[批量] 已载入列表文件 ${file.name}`, null);
    e.target.value = "";
  });

  // Start & Cancel Download
  $("btnStartDownload").addEventListener("click", async () => {
    const text = urlInput.value.trim();
    if (!countValidURLs(text)) {
      appendLog("warn", "[提示] 请先粘贴至少一个有效的 B 站视频链接", null);
      urlInput.focus();
      return;
    }
    try {
      await apiPost("/api/download", { text, mode: selectedMode });
    } catch (err) {
      appendLog("error", `[错误] ${err.message}`, null);
    }
  });

  $("btnCancelDownload").addEventListener("click", async () => {
    try {
      await apiPost("/api/download/cancel");
    } catch (err) {
      appendLog("error", `[错误] ${err.message}`, null);
    }
  });

  // Open local directories
  document.querySelectorAll("[data-open-dir]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      try {
        await apiPost("/api/open-dir", { kind: btn.dataset.openDir });
      } catch (err) {
        appendLog("error", `[错误] ${err.message}`, null);
      }
    });
  });

  // Native OS folder picker (main Download Studio quick picker + Settings modal browse buttons)
  $("btnPickOutputDir").addEventListener("click", async () => {
    const btn = $("btnPickOutputDir");
    const kind = selectedMode === "a" ? "audio" : "video";
    btn.disabled = true;
    try {
      const res = await apiPost("/api/pick-dir", { kind, persist: true });
      if (!res.cancelled && res.state) {
        renderState(res.state);
      }
    } catch (err) {
      appendLog("error", `[目录] ${err.message}`, null);
    } finally {
      btn.disabled = Boolean(appState && appState.job && appState.job.running);
    }
  });

  document.querySelectorAll("[data-pick-dir]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const kind = btn.dataset.pickDir;
      const inputEl = $(btn.dataset.targetInput);
      btn.disabled = true;
      try {
        const res = await apiPost("/api/pick-dir", {
          kind,
          current: inputEl ? inputEl.value : "",
          persist: false,
        });
        if (!res.cancelled && res.path && inputEl) {
          inputEl.value = res.path;
        }
      } catch (err) {
        appendLog("error", `[目录] ${err.message}`, null);
      } finally {
        btn.disabled = false;
      }
    });
  });

  // Cookie modal & drag-drop
  const openCookieModal = () => openModal("cookieModal");
  $("btnOpenCookieModal").addEventListener("click", openCookieModal);
  $("cookiePill").addEventListener("click", openCookieModal);

  $("btnCheckCookie").addEventListener("click", async () => {
    try {
      await apiPost("/api/cookies/check");
    } catch (err) {
      appendLog("error", `[错误] ${err.message}`, null);
    }
  });

  const dropzone = $("cookieDropzone");
  const cookieRawInput = $("cookieRawInput");

  async function loadCookieFile(file) {
    if (!file) return;
    pendingCookieFilename = file.name;
    cookieRawInput.value = await file.text();
    appendLog("info", `[Cookie] 已读取文件 ${file.name}，点击「提取并验证」完成导入`, null);
  }

  $("cookieFileInput").addEventListener("change", (e) => {
    loadCookieFile(e.target.files && e.target.files[0]);
    e.target.value = "";
  });

  dropzone.addEventListener("dragover", (e) => {
    e.preventDefault();
    dropzone.classList.add("dragover");
  });
  dropzone.addEventListener("dragleave", () => dropzone.classList.remove("dragover"));
  dropzone.addEventListener("drop", (e) => {
    e.preventDefault();
    dropzone.classList.remove("dragover");
    if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files[0]) {
      loadCookieFile(e.dataTransfer.files[0]);
    }
  });

  $("btnSubmitCookie").addEventListener("click", async () => {
    const content = cookieRawInput.value;
    if (!content.trim()) {
      appendLog("warn", "[提示] 请先拖入 .txt 文件或粘贴 Cookie 内容（支持 Netscape 或 key=value; ... 格式）", null);
      return;
    }
    try {
      await apiPost("/api/cookies/import", {
        filename: pendingCookieFilename,
        content,
      });
      cookieRawInput.value = "";
      pendingCookieFilename = "粘贴内容";
      closeModal("cookieModal");
    } catch (err) {
      appendLog("error", `${err.message}`, null);
    }
  });

  // Toolchain update
  const triggerToolchainUpdate = async () => {
    try {
      await apiPost("/api/toolchain/update");
    } catch (err) {
      appendLog("error", `[错误] ${err.message}`, null);
    }
  };
  $("btnUpdateDeps").addEventListener("click", triggerToolchainUpdate);
  $("toolchainPill").addEventListener("click", triggerToolchainUpdate);

  // Settings modal
  $("btnOpenSettings").addEventListener("click", () => {
    if (appState) {
      $("cfgMode").value = appState.mode || "all";
      $("cfgJobs").value = String(appState.jobs || 1);
      $("cfgVideoDir").value = appState.videoDir || "";
      $("cfgAudioDir").value = appState.audioDir || "";
      $("cfgCookieDir").value = appState.cookieDir || "";
      $("cfgProxy").value = appState.proxyExplicitEmpty ? "" : (appState.proxy || "");
      $("cfgProxyExplicitEmpty").checked = Boolean(appState.proxyExplicitEmpty);
      $("cfgProxy").disabled = Boolean(appState.proxyExplicitEmpty);
      $("cfgInsecure").checked = Boolean(appState.insecure);
      $("cfgFilePathHint").textContent = `配置文件路径: ${appState.configPath}`;
    }
    openModal("settingsModal");
  });

  $("cfgProxyExplicitEmpty").addEventListener("change", (e) => {
    $("cfgProxy").disabled = e.target.checked;
  });

  $("btnSaveSettings").addEventListener("click", async () => {
    try {
      const payload = {
        mode: $("cfgMode").value,
        jobs: Number($("cfgJobs").value) || 1,
        videoDir: $("cfgVideoDir").value,
        audioDir: $("cfgAudioDir").value,
        cookieDir: $("cfgCookieDir").value,
        proxy: $("cfgProxy").value,
        proxyExplicitEmpty: $("cfgProxyExplicitEmpty").checked,
        insecure: $("cfgInsecure").checked,
      };
      const res = await apiPost("/api/settings", payload);
      if (res.state) {
        setActiveModeUI(res.state.mode);
        renderState(res.state);
      }
      closeModal("settingsModal");
    } catch (err) {
      appendLog("error", `[设置] ${err.message}`, null);
    }
  });

  // Close modal buttons
  document.querySelectorAll("[data-close-modal]").forEach((btn) => {
    btn.addEventListener("click", () => closeModal(btn.dataset.closeModal));
  });

  $("btnClearLog").addEventListener("click", () => {
    logStream.innerHTML = "";
  });

  $("btnQuit").addEventListener("click", async () => {
    try {
      await apiPost("/api/shutdown");
    } catch (_) {}
    appendLog("info", "[退出] 后台服务已关闭，现在可以关闭此窗口。", null);
    window.close();
  });

  // Connect SSE stream
  function connectEvents() {
    const es = new EventSource("/api/events");
    es.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data);
        if (msg.type === "state" && msg.state) {
          renderState(msg.state);
        } else if (msg.type === "log") {
          appendLog(msg.level, msg.text, msg.ts);
        } else if (msg.type === "progress") {
          progressPanel.classList.add("running");
          renderJobMetrics(msg);
        }
      } catch (_) {}
    };
    es.onerror = () => {
      es.close();
      setTimeout(connectEvents, 2000);
    };
  }

  appendLog("info", "bili-dl 桌面工作台已启动。", null);
  connectEvents();
})();
