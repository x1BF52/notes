(() => {
  // 1. Theme switcher: auto (system) -> light -> dark
  const root = document.documentElement;
  const toggleBtn = document.getElementById("theme-toggle");
  const getTheme = () => {
    const v = root.getAttribute("data-theme");
    return v === "light" || v === "dark" ? v : "auto";
  };
  const renderThemeBtn = () => {
    if (!toggleBtn) return;
    const cur = getTheme();
    if (cur === "light") {
      toggleBtn.textContent = "☀";
      toggleBtn.title = "主题：浅色（点击切暗色）";
    } else if (cur === "dark") {
      toggleBtn.textContent = "☾";
      toggleBtn.title = "主题：暗色（点击跟随系统）";
    } else {
      toggleBtn.textContent = "◐";
      toggleBtn.title = "主题：跟随系统（点击切浅色）";
    }
  };
  renderThemeBtn();
  if (toggleBtn) {
    toggleBtn.addEventListener("click", () => {
      const cur = getTheme();
      const next = cur === "auto" ? "light" : (cur === "light" ? "dark" : "auto");
      if (next === "auto") {
        root.removeAttribute("data-theme");
        try { localStorage.removeItem("notes-theme"); } catch (_) {}
      } else {
        root.setAttribute("data-theme", next);
        try { localStorage.setItem("notes-theme", next); } catch (_) {}
      }
      renderThemeBtn();
    });
  }

  // 2. Mobile header drawer toggle + ESC / outside click close
  const navSwitch = document.getElementById("nav-switch");
  const mobileDrawer = document.getElementById("mobile-drawer");
  if (navSwitch && mobileDrawer) {
    const closeDrawer = () => {
      mobileDrawer.hidden = true;
      navSwitch.classList.remove("open");
      navSwitch.setAttribute("aria-expanded", "false");
    };
    navSwitch.addEventListener("click", (e) => {
      e.stopPropagation();
      const willOpen = mobileDrawer.hidden;
      mobileDrawer.hidden = !willOpen;
      navSwitch.classList.toggle("open", willOpen);
      navSwitch.setAttribute("aria-expanded", String(willOpen));
    });
    document.addEventListener("click", (e) => {
      if (!mobileDrawer.hidden && !mobileDrawer.contains(e.target) && !navSwitch.contains(e.target)) {
        closeDrawer();
      }
    });
    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape" && !mobileDrawer.hidden) closeDrawer();
    });
  }

  // 2b. Mobile header TOC trigger
  const mobileTocBtn = document.getElementById("mobile-toc-btn");
  const mobileToc = document.getElementById("mobile-toc");
  if (mobileTocBtn && mobileToc) {
    mobileTocBtn.addEventListener("click", () => {
      mobileToc.open = true;
      mobileToc.scrollIntoView({ behavior: "smooth", block: "center" });
    });
    mobileToc.querySelectorAll("a").forEach((a) => {
      a.addEventListener("click", () => { mobileToc.open = false; });
    });
  }

  // 3. Quick search focus with "/" hotkey (targets visible search input)
  document.addEventListener("keydown", (e) => {
    if (e.key !== "/" || e.ctrlKey || e.metaKey || e.altKey || e.isComposing) return;
    const active = document.activeElement;
    const tag = (active && active.tagName || "").toLowerCase();
    if (tag === "input" || tag === "textarea" || tag === "select" || (active && active.isContentEditable)) return;
    const inputs = document.querySelectorAll('input[type="search"][name="q"]');
    for (const inp of inputs) {
      if (inp.offsetParent !== null) {
        e.preventDefault();
        inp.focus();
        inp.select();
        return;
      }
    }
  });

  // 4. Reusable code block toolbar (language label + non-overlapping copy button)
  const enhanceCodeBlocks = (container) => {
    if (!container) return;
    container.querySelectorAll("pre").forEach((pre) => {
      if (pre.dataset.enhanced === "1") return;
      pre.dataset.enhanced = "1";

      const codeEl = pre.querySelector("code");
      let lang = "";
      if (codeEl && codeEl.className) {
        const m = codeEl.className.match(/language-([a-z0-9_+-]+)/i);
        if (m) lang = m[1].toLowerCase();
      }

      const wrap = document.createElement("div");
      wrap.className = "code-block";
      const head = document.createElement("div");
      head.className = "code-head";

      const label = document.createElement("span");
      label.className = "code-lang";
      label.textContent = lang || "code";

      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "copy-btn";
      btn.textContent = "复制";
      btn.addEventListener("click", async () => {
        const text = (codeEl ? codeEl.innerText : pre.innerText) || pre.textContent || "";
        try {
          await navigator.clipboard.writeText(text);
          btn.textContent = "已复制";
          setTimeout(() => { btn.textContent = "复制"; }, 1400);
        } catch (_) {
          btn.textContent = "复制失败";
          setTimeout(() => { btn.textContent = "复制"; }, 1400);
        }
      });

      head.appendChild(label);
      head.appendChild(btn);
      pre.parentNode.insertBefore(wrap, pre);
      wrap.appendChild(head);
      wrap.appendChild(pre);
    });
  };
  document.querySelectorAll(".markdown-body").forEach(enhanceCodeBlocks);

  // 4b. Desktop TOC active section highlight
  const desktopToc = document.getElementById("desktop-toc");
  if (desktopToc) {
    const links = Array.from(desktopToc.querySelectorAll("a[data-toc-id]"));
    const items = links
      .map((a) => ({ link: a, el: document.getElementById(a.getAttribute("data-toc-id")) }))
      .filter((x) => x.el);

    if (items.length > 0) {
      let currentId = "";
      const setActive = (id) => {
        if (!id || id === currentId) return;
        currentId = id;
        for (const it of items) {
          it.link.classList.toggle("is-active", it.el.id === id);
        }
      };

      const updateOnScroll = () => {
        const offset = 110;
        let picked = items[0].el.id;
        for (const it of items) {
          if (it.el.getBoundingClientRect().top <= offset) {
            picked = it.el.id;
          } else {
            break;
          }
        }
        setActive(picked);
      };

      let ticking = false;
      window.addEventListener("scroll", () => {
        if (ticking) return;
        ticking = true;
        window.requestAnimationFrame(() => {
          updateOnScroll();
          ticking = false;
        });
      }, { passive: true });
      updateOnScroll();
    }
  }

  // 5. Confirm dialogs on destructive / sensitive forms
  document.querySelectorAll("form[data-confirm]").forEach((form) => {
    form.addEventListener("submit", (e) => {
      if (!window.confirm(form.getAttribute("data-confirm"))) {
        e.preventDefault();
      }
    });
  });

  // 5b. Admin row-menu exclusive open + outside click / ESC close + copy link
  const rowMenus = Array.from(document.querySelectorAll("details.row-menu"));
  if (rowMenus.length > 0) {
    rowMenus.forEach((menu) => {
      menu.addEventListener("toggle", () => {
        if (menu.open) {
          rowMenus.forEach((other) => { if (other !== menu) other.open = false; });
        }
      });
    });
    document.addEventListener("click", (e) => {
      rowMenus.forEach((menu) => {
        if (menu.open && !menu.contains(e.target)) menu.open = false;
      });
    });
    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape") rowMenus.forEach((m) => { m.open = false; });
    });
  }

  document.querySelectorAll(".copy-link-btn").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const rel = btn.getAttribute("data-url") || "";
      const full = window.location.origin + rel;
      try {
        await navigator.clipboard.writeText(full);
        const orig = btn.textContent;
        btn.textContent = "已复制链接";
        setTimeout(() => { btn.textContent = orig; }, 1200);
      } catch (_) {}
    });
  });

  // 5c. Admin on-demand batch selection bar & safety confirms
  const selectAll = document.getElementById("select-all");
  const batchForm = document.getElementById("batch-form");
  const batchAction = document.getElementById("batch-action");
  const batchClear = document.getElementById("batch-clear");
  const countEl = document.getElementById("selected-count");
  if (selectAll && batchForm) {
    const checks = Array.from(document.querySelectorAll(".row-check"));
    const syncCount = () => {
      const checked = checks.filter((c) => c.checked).length;
      if (countEl) countEl.textContent = "已选 " + checked + " 篇";
      selectAll.checked = checks.length > 0 && checked === checks.length;
      selectAll.indeterminate = checked > 0 && checked < checks.length;
      batchForm.classList.toggle("is-hidden", checked === 0);
    };
    selectAll.addEventListener("change", () => {
      checks.forEach((c) => { c.checked = selectAll.checked; });
      syncCount();
    });
    checks.forEach((c) => c.addEventListener("change", syncCount));
    if (batchClear) {
      batchClear.addEventListener("click", () => {
        checks.forEach((c) => { c.checked = false; });
        syncCount();
      });
    }
    syncCount();

    batchForm.addEventListener("submit", (e) => {
      const checked = checks.filter((c) => c.checked).length;
      const act = batchAction ? batchAction.value : "";
      if (!act) {
        e.preventDefault();
        window.alert("请先选择要执行的批量操作。");
        return;
      }
      if (checked === 0) {
        e.preventDefault();
        window.alert("请先勾选至少一篇文章。");
        return;
      }
      if (act === "public" && !window.confirm("确认将所选的 " + checked + " 篇文章全部设为公开？任何访客均可阅读。")) {
        e.preventDefault();
        return;
      }
      if (act === "delete" && !window.confirm("确认永久删除所选的 " + checked + " 篇文章？此操作不可撤销。")) {
        e.preventDefault();
      }
    });
  }

  // 6. Markdown editor helpers (safe draft guard, in-place Ctrl+S, AbortController preview)
  const form = document.getElementById("post-form");
  const textarea = document.getElementById("content");
  if (!form || !textarea) return;

  const saveStatus = document.getElementById("save-status");
  const saveStayBtn = document.getElementById("btn-save-stay");
  const copyDraftBtn = document.getElementById("copy-draft-btn");

  let dirty = form.dataset.dirty === "true";
  let uploading = false;
  form.addEventListener("input", () => {
    dirty = true;
    if (saveStatus) {
      saveStatus.textContent = "未保存";
      saveStatus.className = "save-status is-dirty";
    }
  });
  form.addEventListener("submit", (e) => {
    if (uploading) {
      e.preventDefault();
      window.alert("图片正在上传中，请等待上传完成后再保存。");
      return;
    }
    dirty = false;
    if (saveStatus) {
      saveStatus.textContent = "保存中…";
      saveStatus.className = "save-status";
    }
  });
  window.addEventListener("beforeunload", (e) => {
    if (dirty) {
      e.preventDefault();
      e.returnValue = "";
    }
  });

  // Ctrl+S / Cmd+S triggers in-place Save (stays in editor)
  document.addEventListener("keydown", (e) => {
    if (e.isComposing) return;
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "s") {
      e.preventDefault();
      if (saveStayBtn) {
        form.requestSubmit(saveStayBtn);
      } else {
        form.requestSubmit();
      }
    }
  });

  if (copyDraftBtn) {
    copyDraftBtn.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(textarea.value);
        copyDraftBtn.textContent = "已复制正文";
        setTimeout(() => { copyDraftBtn.textContent = "复制我的正文"; }, 1600);
      } catch (_) {}
    });
  }

  // 6b. Optional image upload to NodeImage (button / Ctrl+V paste / drag-and-drop)
  const uploadBtn = document.getElementById("btn-upload-image");
  const fileInput = document.getElementById("image-file-input");
  const csrfInput = document.getElementById("csrf-token");

  if (uploadBtn && fileInput && csrfInput) {
    const isPrivateSelected = () => {
      const checked = form.querySelector('input[name="visibility"]:checked');
      return !checked || checked.value !== "public";
    };
    const sanitizeAlt = (name) => {
      const base = (name || "image").replace(/\.[^.]+$/, "");
      return base.replace(/[\r\n\[\]()\\<>]+/g, " ").trim() || "image";
    };
    const insertAtCursor = (text) => {
      const start = textarea.selectionStart || 0;
      const end = textarea.selectionEnd || 0;
      const val = textarea.value;
      textarea.value = val.slice(0, start) + text + val.slice(end);
      if (document.activeElement === textarea) {
        const pos = start + text.length;
        textarea.selectionStart = textarea.selectionEnd = pos;
      }
      dirty = true;
    };
    const replaceToken = (token, replacement) => {
      const idx = textarea.value.indexOf(token);
      if (idx === -1) {
        if (replacement) {
          const sep = textarea.value && !textarea.value.endsWith("\n") ? "\n" : "";
          textarea.value = textarea.value + sep + replacement + "\n";
          dirty = true;
        }
        return;
      }
      const hadFocus = document.activeElement === textarea;
      const oldSel = textarea.selectionStart || 0;
      textarea.value = textarea.value.slice(0, idx) + replacement + textarea.value.slice(idx + token.length);
      if (hadFocus) {
        const pos = oldSel >= idx && oldSel <= idx + token.length ? idx + replacement.length : oldSel + (oldSel > idx ? replacement.length - token.length : 0);
        textarea.selectionStart = textarea.selectionEnd = Math.max(0, pos);
      }
      dirty = true;
    };

    const uploadImageFile = async (file) => {
      if (!file) return;
      if (uploading) {
        if (saveStatus) {
          saveStatus.textContent = "上一张图片仍在上传中…";
          saveStatus.className = "save-status is-warn";
        }
        return;
      }
      if (file.size > 10 * 1024 * 1024) {
        window.alert("图片过大（最大支持 10 MB）。");
        return;
      }
      if (isPrivateSelected()) {
        const ok = window.confirm("当前文章为「私密」状态，上传到 NodeImage 将生成公网可访问直链。确认继续上传？");
        if (!ok) return;
      }

      uploading = true;
      uploadBtn.disabled = true;
      const origLabel = uploadBtn.textContent;
      uploadBtn.textContent = "上传中…";
      if (saveStatus) {
        saveStatus.textContent = "上传图片中…";
        saveStatus.className = "save-status";
      }

      const placeholder = "![上传图片中…](uploading-" + Date.now() + ")";
      insertAtCursor(placeholder);

      try {
        const fd = new FormData();
        fd.append("image", file, file.name || "image.png");
        const res = await fetch("/upload-image", {
          method: "POST",
          headers: { "X-CSRF-Token": csrfInput.value },
          body: fd
        });
        let data = {};
        try { data = await res.json(); } catch (_) {}
        if (!res.ok || !data.url) {
          replaceToken(placeholder, "");
          window.alert("上传失败：" + (data.error || ("HTTP " + res.status)));
          if (saveStatus) {
            saveStatus.textContent = "上传失败";
            saveStatus.className = "save-status is-warn";
          }
          return;
        }
        const md = "![" + sanitizeAlt(file.name) + "](" + data.url + ")";
        replaceToken(placeholder, md);
        if (saveStatus) {
          saveStatus.textContent = "未保存";
          saveStatus.className = "save-status is-dirty";
        }
      } catch (_) {
        replaceToken(placeholder, "");
        window.alert("上传请求异常，请检查网络后重试。");
        if (saveStatus) {
          saveStatus.textContent = "上传异常";
          saveStatus.className = "save-status is-warn";
        }
      } finally {
        uploading = false;
        uploadBtn.disabled = false;
        uploadBtn.textContent = origLabel;
        fileInput.value = "";
      }
    };

    uploadBtn.addEventListener("click", () => {
      if (!uploading) fileInput.click();
    });
    fileInput.addEventListener("change", () => {
      if (fileInput.files && fileInput.files[0]) {
        uploadImageFile(fileInput.files[0]);
      }
    });
    textarea.addEventListener("paste", (e) => {
      const items = e.clipboardData && e.clipboardData.items;
      if (!items) return;
      for (const it of items) {
        if (it.kind === "file" && it.type && it.type.startsWith("image/")) {
          const f = it.getAsFile();
          if (f) {
            e.preventDefault();
            uploadImageFile(f);
            return;
          }
        }
      }
    });
    textarea.addEventListener("dragover", (e) => {
      if (e.dataTransfer && Array.from(e.dataTransfer.types || []).includes("Files")) {
        e.preventDefault();
        textarea.classList.add("is-dragover");
      }
    });
    textarea.addEventListener("dragleave", () => {
      textarea.classList.remove("is-dragover");
    });
    textarea.addEventListener("drop", (e) => {
      textarea.classList.remove("is-dragover");
      const files = e.dataTransfer && e.dataTransfer.files;
      if (!files || !files.length) return;
      for (const f of files) {
        if (f.type && f.type.startsWith("image/")) {
          e.preventDefault();
          uploadImageFile(f);
          return;
        }
      }
    });
  }

  const tabEdit = document.getElementById("tab-edit");
  const tabPreview = document.getElementById("tab-preview");
  const previewPane = document.getElementById("preview-pane");

  if (tabEdit && tabPreview && previewPane && csrfInput) {
    let previewCtrl = null;
    let lastPreviewSrc = null;
    let editScroll = 0;
    let previewScroll = 0;

    tabEdit.addEventListener("click", () => {
      if (previewCtrl) {
        previewCtrl.abort();
        previewCtrl = null;
      }
      previewScroll = previewPane.scrollTop;
      tabEdit.classList.add("active");
      tabPreview.classList.remove("active");
      textarea.hidden = false;
      previewPane.hidden = true;
      textarea.scrollTop = editScroll;
    });

    tabPreview.addEventListener("click", async () => {
      editScroll = textarea.scrollTop;
      tabPreview.classList.add("active");
      tabEdit.classList.remove("active");
      textarea.hidden = true;
      previewPane.hidden = false;

      if (lastPreviewSrc === textarea.value && previewPane.dataset.rendered === "1") {
        previewPane.scrollTop = previewScroll;
        return;
      }

      if (previewCtrl) previewCtrl.abort();
      previewCtrl = new AbortController();
      const src = textarea.value;
      previewPane.dataset.rendered = "0";
      lastPreviewSrc = null;
      previewPane.textContent = "渲染预览中…";

      try {
        const res = await fetch("/preview", {
          method: "POST",
          signal: previewCtrl.signal,
          headers: {
            "Content-Type": "text/plain; charset=utf-8",
            "X-CSRF-Token": csrfInput.value
          },
          body: src
        });
        if (!res.ok) {
          previewPane.textContent = "预览失败 (" + res.status + ")";
          return;
        }
        previewPane.innerHTML = await res.text();
        previewPane.dataset.rendered = "1";
        lastPreviewSrc = src;
        enhanceCodeBlocks(previewPane);
        previewPane.scrollTop = previewScroll;
      } catch (err) {
        if (err && err.name === "AbortError") return;
        previewPane.textContent = "预览请求异常";
      }
    });
  }
})();
