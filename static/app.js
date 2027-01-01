(() => {
  // 0. Clear pending editor submit draft ONLY on server-confirmed save (?saved=1), then clean URL
  const DRAFT_LAST_KEY = "notes-last-submit-draft-key";
  const urlParams = new URLSearchParams(window.location.search);
  const confirmedSaved = urlParams.get("saved") === "1";
  if (confirmedSaved) {
    try {
      const lastKey = sessionStorage.getItem(DRAFT_LAST_KEY);
      if (lastKey) sessionStorage.removeItem(lastKey);
      sessionStorage.removeItem(DRAFT_LAST_KEY);
      sessionStorage.removeItem("notes-pending-draft:" + window.location.pathname);
    } catch (_) {}
    // Strip ?saved=1 cleanly on article pages so copied/shared URLs stay clean
    if (window.location.pathname.startsWith("/p/") && window.history && typeof window.history.replaceState === "function") {
      urlParams.delete("saved");
      const nextQS = urlParams.toString();
      const cleanURL = window.location.pathname + (nextQS ? "?" + nextQS : "") + window.location.hash;
      try { window.history.replaceState(null, "", cleanURL); } catch (_) {}
    }
  }

  // Shared clipboard helper with safe timer reset & failure feedback
  const copyWithFeedback = async (btn, text, okText, failText) => {
    if (!btn) return;
    if (!btn.dataset.origLabel) btn.dataset.origLabel = btn.textContent;
    if (btn._copyTimer) clearTimeout(btn._copyTimer);
    try {
      await navigator.clipboard.writeText(text);
      btn.textContent = okText || "已复制";
    } catch (_) {
      btn.textContent = failText || "复制失败";
    }
    btn._copyTimer = setTimeout(() => {
      btn.textContent = btn.dataset.origLabel;
      btn._copyTimer = null;
    }, 1400);
  };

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
      toggleBtn.title = "主题：浅色（点击切暗色）";
      toggleBtn.setAttribute("aria-label", "当前主题：浅色，点击切换暗色");
    } else if (cur === "dark") {
      toggleBtn.title = "主题：暗色（点击跟随系统）";
      toggleBtn.setAttribute("aria-label", "当前主题：暗色，点击跟随系统");
    } else {
      toggleBtn.title = "主题：跟随系统（点击切浅色）";
      toggleBtn.setAttribute("aria-label", "当前主题：跟随系统，点击切换浅色");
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

  // 1b. Deepen header hairline slightly after page scrolls
  const siteHeader = document.getElementById("header");
  if (siteHeader) {
    let hdrTick = false;
    const syncHeaderBorder = () => {
      siteHeader.classList.toggle("is-scrolled", window.scrollY > 6);
      hdrTick = false;
    };
    syncHeaderBorder();
    window.addEventListener("scroll", () => {
      if (hdrTick) return;
      hdrTick = true;
      window.requestAnimationFrame(syncHeaderBorder);
    }, { passive: true });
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
      btn.addEventListener("click", () => {
        const text = (codeEl ? codeEl.innerText : pre.innerText) || pre.textContent || "";
        copyWithFeedback(btn, text, "已复制", "复制失败");
      });

      head.appendChild(label);
      head.appendChild(btn);
      pre.parentNode.insertBefore(wrap, pre);
      wrap.appendChild(head);
      wrap.appendChild(pre);
    });
  };
  // 4a. Responsive table wrapper + smart column width protection (prevents mid-word crushing)
  const enhanceTables = (container) => {
    if (!container) return;
    container.querySelectorAll("table").forEach((table) => {
      if (table.dataset.enhanced === "1") return;
      table.dataset.enhanced = "1";

      if (!table.parentElement || !table.parentElement.classList.contains("table-wrap")) {
        const wrap = document.createElement("div");
        wrap.className = "table-wrap";
        table.parentNode.insertBefore(wrap, table);
        wrap.appendChild(table);
      }

      const bodyRows = Array.from(table.querySelectorAll("tbody tr"));
      if (bodyRows.length === 0) return;

      const colCount = bodyRows.reduce((m, r) => Math.max(m, r.children.length), 0);
      const stats = Array.from({ length: colCount }, () => ({
        maxLen: 0,
        allCompact: true,
        hasProse: false,
      }));

      for (const row of bodyRows) {
        Array.from(row.children).forEach((cell, idx) => {
          const text = (cell.textContent || "").trim().replace(/\s+/g, " ");
          const len = text.length;
          const st = stats[idx];
          if (!st || len === 0) return;
          if (len > st.maxLen) st.maxLen = len;
          // Only lock nowrap for pure ASCII unbroken tokens (MD5/hex/flags/versions) or very short labels (<= 10 chars)
          // so Chinese prose columns wrap naturally instead of forcing horizontal scroll.
          const isAsciiToken = /^[\x21-\x7e]{1,36}$/.test(text);
          const isShortLabel = len <= 10;
          if (!(isAsciiToken || isShortLabel)) {
            st.allCompact = false;
          }
          if (len > 40) {
            st.hasProse = true;
          }
        });
      }

      const allRows = Array.from(table.querySelectorAll("tr"));
      for (let idx = 0; idx < colCount; idx++) {
        const st = stats[idx];
        if (!st || st.maxLen === 0) continue;
        let cls = "";
        if (st.allCompact) {
          cls = "col-nowrap";
        } else if (st.hasProse) {
          cls = "col-wide";
        }
        if (!cls) continue;
        for (const row of allRows) {
          const cell = row.children[idx];
          if (cell) cell.classList.add(cls);
        }
      }
    });
  };

  document.querySelectorAll(".markdown-body").forEach((el) => {
    enhanceCodeBlocks(el);
    enhanceTables(el);
  });

  // 4b. Desktop TOC active section highlight (skips work when hidden, handles bottom-of-page last item)
  const desktopToc = document.getElementById("desktop-toc");
  const asideFixed = document.querySelector(".article-aside-fixed");
  if (desktopToc) {
    const links = Array.from(desktopToc.querySelectorAll("a[data-toc-id]"));
    const items = links
      .map((a) => ({ link: a, el: document.getElementById(a.getAttribute("data-toc-id")) }))
      .filter((x) => x.el);

    if (items.length > 0) {
      let currentId = "";
      const isTocVisible = () => !asideFixed || window.getComputedStyle(asideFixed).display !== "none";
      const setActive = (id) => {
        if (!id || id === currentId) return;
        currentId = id;
        for (const it of items) {
          const active = it.el.id === id;
          it.link.classList.toggle("is-active", active);
          if (active && desktopToc.scrollHeight > desktopToc.clientHeight) {
            const linkRect = it.link.getBoundingClientRect();
            const tocRect = desktopToc.getBoundingClientRect();
            if (linkRect.top < tocRect.top + 8) {
              desktopToc.scrollTop += (linkRect.top - tocRect.top) - 24;
            } else if (linkRect.bottom > tocRect.bottom - 8) {
              desktopToc.scrollTop += (linkRect.bottom - tocRect.bottom) + 24;
            }
          }
        }
      };

      const updateOnScroll = () => {
        if (!isTocVisible()) return;
        const nearBottom = (window.innerHeight + window.scrollY) >= (document.documentElement.scrollHeight - 24);
        if (nearBottom) {
          setActive(items[items.length - 1].el.id);
          return;
        }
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
        if (ticking || !isTocVisible()) return;
        ticking = true;
        window.requestAnimationFrame(() => {
          updateOnScroll();
          ticking = false;
        });
      }, { passive: true });
      window.addEventListener("resize", updateOnScroll, { passive: true });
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

  // 5b. Admin row-menu exclusive open + viewport flip-up + outside click / ESC close + copy link
  const rowMenus = Array.from(document.querySelectorAll("details.row-menu"));
  if (rowMenus.length > 0) {
    rowMenus.forEach((menu) => {
      menu.addEventListener("toggle", () => {
        const pop = menu.querySelector(".row-menu-pop");
        if (menu.open) {
          rowMenus.forEach((other) => { if (other !== menu) other.open = false; });
          if (pop) {
            pop.classList.remove("open-up");
            const summaryRect = menu.getBoundingClientRect();
            const bottomGuard = document.body.classList.contains("has-batch-bar") ? 116 : 16;
            const spaceBelow = window.innerHeight - summaryRect.bottom - bottomGuard;
            const spaceAbove = summaryRect.top - 56;
            if (spaceBelow < 185 && spaceAbove > spaceBelow) {
              pop.classList.add("open-up");
            }
          }
        } else if (pop) {
          pop.classList.remove("open-up");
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
    btn.addEventListener("click", () => {
      const rel = btn.getAttribute("data-url") || "";
      copyWithFeedback(btn, window.location.origin + rel, "已复制链接", "复制失败");
    });
  });

  document.querySelectorAll(".copy-text-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      const val = btn.getAttribute("data-copy-text") || "";
      if (!val) return;
      copyWithFeedback(btn, val, "已复制", "复制失败");
    });
  });

  // 5b1. Client-side PNG/JPEG -> WebP conversion before upload (zero server CPU/RAM cost)
  const MAX_RAW_CONVERT_BYTES = 30 * 1024 * 1024;
  const MAX_UPLOAD_BYTES = 10 * 1024 * 1024;
  const MAX_CANVAS_DIM = 16384;
  const MAX_CANVAS_PIXELS = 16 * 1024 * 1024; // Safe ceiling for iOS Safari canvas memory

  const isConvertibleToWebP = (file) => {
    if (!file) return false;
    if (file.type === "image/png" || file.type === "image/jpeg") return true;
    return !file.type && /\.(png|jpe?g)$/i.test(file.name || "");
  };

  const replaceExtWithWebP = (name) => {
    const clean = (name || "image").trim();
    const base = clean.replace(/\.(png|jpe?g|bmp|tiff?)$/i, "") || "image";
    return base + ".webp";
  };

  // Detect APNG by scanning PNG chunks before IDAT for an acTL chunk (avoid flattening animated PNGs)
  const isAnimatedPNG = async (file) => {
    if (!file || typeof file.slice !== "function" || typeof file.slice(0, 1).arrayBuffer !== "function") {
      return false;
    }
    try {
      const buf = await file.slice(0, 4096).arrayBuffer();
      const b = new Uint8Array(buf);
      if (b.length < 33 || b[0] !== 0x89 || b[1] !== 0x50 || b[2] !== 0x4e || b[3] !== 0x47) {
        return false;
      }
      let offset = 8;
      while (offset + 8 <= b.length) {
        const len = ((b[offset] << 24) | (b[offset + 1] << 16) | (b[offset + 2] << 8) | b[offset + 3]) >>> 0;
        const t0 = b[offset + 4], t1 = b[offset + 5], t2 = b[offset + 6], t3 = b[offset + 7];
        // "acTL"
        if (t0 === 0x61 && t1 === 0x63 && t2 === 0x54 && t3 === 0x4c) return true;
        // "IDAT" (acTL must appear before first IDAT)
        if (t0 === 0x49 && t1 === 0x44 && t2 === 0x41 && t3 === 0x54) return false;
        offset += 12 + len;
      }
    } catch (_) {}
    return false;
  };

  const maybeConvertToWebP = async (file) => {
    const origName = (file && file.name) || (file && file.type === "image/jpeg" ? "image.jpg" : "image.png");
    if (!isConvertibleToWebP(file) || file.size === 0 || file.size > MAX_RAW_CONVERT_BYTES) {
      return { file, name: origName };
    }
    if ((file.type === "image/png" || /\.png$/i.test(origName)) && (await isAnimatedPNG(file))) {
      return { file, name: origName };
    }

    let bitmap = null;
    let objURL = "";
    let canvas = null;
    try {
      let src = null;
      let w = 0;
      let h = 0;
      if (typeof window.createImageBitmap === "function") {
        try {
          bitmap = await window.createImageBitmap(file, { imageOrientation: "from-image" });
        } catch (_) {
          bitmap = await window.createImageBitmap(file);
        }
        src = bitmap;
        w = bitmap.width;
        h = bitmap.height;
      } else {
        objURL = URL.createObjectURL(file);
        const img = await new Promise((resolve, reject) => {
          const el = new Image();
          el.onload = () => resolve(el);
          el.onerror = reject;
          el.src = objURL;
        });
        src = img;
        w = img.naturalWidth || img.width;
        h = img.naturalHeight || img.height;
      }
      if (!w || !h || w > MAX_CANVAS_DIM || h > MAX_CANVAS_DIM || w * h > MAX_CANVAS_PIXELS) {
        return { file, name: origName };
      }

      canvas = document.createElement("canvas");
      canvas.width = w;
      canvas.height = h;
      const ctx = canvas.getContext("2d");
      if (!ctx) return { file, name: origName };
      ctx.drawImage(src, 0, 0, w, h);

      const blob = await new Promise((resolve) => {
        let settled = false;
        const done = (v) => {
          if (settled) return;
          settled = true;
          window.clearTimeout(timer);
          resolve(v);
        };
        const timer = window.setTimeout(() => done(null), 15000);
        try {
          canvas.toBlob(done, "image/webp", 0.9);
        } catch (_) {
          done(null);
        }
      });

      if (blob && blob.type === "image/webp" && blob.size > 0 && blob.size < file.size) {
        return { file: blob, name: replaceExtWithWebP(origName) };
      }
    } catch (_) {
      // Fallback to original file silently
    } finally {
      if (canvas) { canvas.width = 0; canvas.height = 0; }
      if (bitmap && typeof bitmap.close === "function") bitmap.close();
      if (objURL) URL.revokeObjectURL(objURL);
    }
    return { file, name: origName };
  };

  // 5b2. Admin NodeImage direct public uploader
  const adminUploadBtn = document.getElementById("admin-upload-btn");
  const adminImageInput = document.getElementById("admin-image-input");
  const adminUploadStatus = document.getElementById("admin-upload-status");
  if (adminUploadBtn && adminImageInput) {
    adminUploadBtn.addEventListener("click", () => {
      adminImageInput.value = "";
      adminImageInput.click();
    });
    adminImageInput.addEventListener("change", async () => {
      const file = adminImageInput.files && adminImageInput.files[0];
      if (!file) return;
      const convertible = isConvertibleToWebP(file);
      if ((!convertible && file.size > MAX_UPLOAD_BYTES) || file.size > MAX_RAW_CONVERT_BYTES) {
        window.alert(convertible ? "原图过大（请控制在 30 MB 以内，转 WebP 后不超过 10 MB）。" : "图片过大（最大支持 10 MB）。");
        return;
      }
      adminUploadBtn.disabled = true;
      if (adminUploadStatus) {
        adminUploadStatus.textContent = "正在处理并上传…";
        adminUploadStatus.className = "save-status is-dirty";
      }
      try {
        const prepared = await maybeConvertToWebP(file);
        if (prepared.file.size > MAX_UPLOAD_BYTES) {
          throw new Error("转码后图片仍超过 10 MB");
        }
        const fd = new FormData();
        fd.append("image", prepared.file, prepared.name);
        const res = await fetch("/upload-image", {
          method: "POST",
          headers: { "X-CSRF-Token": adminUploadBtn.getAttribute("data-csrf") || "" },
          body: fd
        });
        let data = {};
        try { data = await res.json(); } catch (_) {}
        if (!res.ok || !data.url) {
          throw new Error(data.error || ("HTTP " + res.status));
        }
        window.location.href = "/admin?tab=images";
      } catch (err) {
        if (adminUploadStatus) {
          adminUploadStatus.textContent = "上传失败：" + (err && err.message ? err.message : "网络错误");
          adminUploadStatus.className = "save-status is-warn";
        }
      } finally {
        adminUploadBtn.disabled = false;
      }
    });
  }

  // 5c. Admin on-demand batch selection bar & safety confirms
  const selectAll = document.getElementById("select-all");
  const selectAllMobile = document.getElementById("select-all-mobile");
  const batchForm = document.getElementById("batch-form");
  const batchAction = document.getElementById("batch-action");
  const batchClears = [document.getElementById("batch-clear"), document.getElementById("batch-clear-desktop")].filter(Boolean);
  const countEl = document.getElementById("selected-count");
  if ((selectAll || selectAllMobile) && batchForm) {
    const checks = Array.from(document.querySelectorAll(".row-check"));
    const syncAllBoxes = (allChecked, partial) => {
      [selectAll, selectAllMobile].forEach((el) => {
        if (!el) return;
        el.checked = allChecked;
        el.indeterminate = partial;
      });
    };
    const syncCount = () => {
      const checked = checks.filter((c) => c.checked).length;
      if (countEl) countEl.textContent = "已选 " + checked + " 篇";
      syncAllBoxes(checks.length > 0 && checked === checks.length, checked > 0 && checked < checks.length);
      batchForm.classList.toggle("is-hidden", checked === 0);
      document.body.classList.toggle("has-batch-bar", checked > 0);
      if (checked === 0 && batchAction) {
        batchAction.value = "";
      }
    };
    [selectAll, selectAllMobile].forEach((el) => {
      if (!el) return;
      el.addEventListener("change", () => {
        const next = el.checked;
        checks.forEach((c) => { c.checked = next; });
        syncCount();
      });
    });
    checks.forEach((c) => c.addEventListener("change", syncCount));
    batchClears.forEach((btn) => {
      btn.addEventListener("click", () => {
        checks.forEach((c) => { c.checked = false; });
        syncCount();
      });
    });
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

  // 5c. Adaptive single-row tag clamping on post lists (keeps at least MIN_LIST_TAGS visible on ultra-narrow screens)
  const MIN_LIST_TAGS = 2;
  const clampMetaList = (meta, force) => {
    if (!meta || meta.dataset.tagExpanded === "1") return;
    const tagBox = meta.querySelector(".meta-tags");
    if (!tagBox) return;
    const links = Array.from(tagBox.querySelectorAll("a"));
    const anchor = meta.querySelector("time") || links[0];
    if (!anchor || anchor.getBoundingClientRect().height === 0) return;

    const metaWidth = Math.round(meta.getBoundingClientRect().width);
    if (metaWidth === 0) return;
    if (!force && meta.dataset.tagClampWidth === String(metaWidth)) return;
    meta.dataset.tagClampWidth = String(metaWidth);

    const oldBtn = tagBox.querySelector(".meta-tags-more");
    if (oldBtn) oldBtn.remove();
    links.forEach((a) => { a.hidden = false; });
    if (links.length <= MIN_LIST_TAGS) return;

    const fitsSingleRow = (el) => {
      const aRect = anchor.getBoundingClientRect();
      return el.getBoundingClientRect().top < aRect.top + Math.max(4, aRect.height * 0.65);
    };

    if (links.every(fitsSingleRow)) return;

    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "meta-tags-more";
    btn.setAttribute("aria-expanded", "false");
    btn.addEventListener("click", () => {
      meta.dataset.tagExpanded = "1";
      links.forEach((a) => { a.hidden = false; });
      btn.remove();
    });
    tagBox.appendChild(btn);

    let visibleCount = links.length;
    while (visibleCount > MIN_LIST_TAGS) {
      visibleCount--;
      links[visibleCount].hidden = true;
      const hiddenLinks = links.slice(visibleCount);
      btn.textContent = "+" + hiddenLinks.length;
      btn.title = hiddenLinks.map((a) => a.textContent.trim()).join(" ");
      if (fitsSingleRow(btn) && fitsSingleRow(links[visibleCount - 1])) {
        break;
      }
    }
  };

  const clampableMetas = Array.from(document.querySelectorAll('.post-meta[data-tag-clamp="1"]'));
  if (clampableMetas.length > 0) {
    const runClampAll = (force) => clampableMetas.forEach((m) => clampMetaList(m, force));
    runClampAll(true);
    window.addEventListener("load", () => runClampAll(true), { once: true });
    if (document.fonts && document.fonts.ready) {
      document.fonts.ready.then(() => runClampAll(true)).catch(() => {});
    }
    if ("ResizeObserver" in window) {
      const ro = new ResizeObserver((entries) => {
        for (const entry of entries) {
          clampMetaList(entry.target, false);
        }
      });
      clampableMetas.forEach((m) => ro.observe(m));
    } else {
      let resizeTimer = 0;
      window.addEventListener("resize", () => {
        window.clearTimeout(resizeTimer);
        resizeTimer = window.setTimeout(() => runClampAll(false), 80);
      }, { passive: true });
    }
  }

  // 6. Markdown editor helpers (safe draft guard, in-place Ctrl+S, AbortController preview)
  const form = document.getElementById("post-form");
  const textarea = document.getElementById("content");
  if (!form || !textarea) return;

  const saveStatus = document.getElementById("save-status");
  const saveStayBtn = document.getElementById("btn-save-stay");
  const copyDraftBtn = document.getElementById("copy-draft-btn");
  const titleInput = document.getElementById("title");
  const slugInput = document.getElementById("slug");
  const tagsInput = document.getElementById("tags");
  const summaryInput = document.getElementById("summary");
  const pinnedInput = form.querySelector('input[name="pinned"]');
  const visInputs = Array.from(form.querySelectorAll('input[name="visibility"]'));
  const draftBar = document.getElementById("draft-restore-bar");
  const draftRestoreBtn = document.getElementById("btn-draft-restore");
  const draftDiscardBtn = document.getElementById("btn-draft-discard");
  const draftKey = "notes-pending-draft:" + window.location.pathname;

  const getVisValue = () => {
    const c = visInputs.find((r) => r.checked);
    return c ? c.value : "private";
  };

  if (!confirmedSaved && draftBar && draftRestoreBtn && draftDiscardBtn) {
    try {
      const rawDraft = sessionStorage.getItem(draftKey);
      if (rawDraft) {
        const savedDraft = JSON.parse(rawDraft);
        const freshEnough = !savedDraft || !savedDraft.ts || (Date.now() - savedDraft.ts) < 24 * 60 * 60 * 1000;
        const differs = freshEnough && savedDraft && (
          (typeof savedDraft.content === "string" && savedDraft.content !== textarea.value) ||
          (titleInput && typeof savedDraft.title === "string" && savedDraft.title !== titleInput.value) ||
          (tagsInput && typeof savedDraft.tags === "string" && savedDraft.tags !== tagsInput.value) ||
          (slugInput && typeof savedDraft.slug === "string" && savedDraft.slug !== slugInput.value) ||
          (summaryInput && typeof savedDraft.summary === "string" && savedDraft.summary !== summaryInput.value) ||
          (typeof savedDraft.visibility === "string" && savedDraft.visibility !== getVisValue()) ||
          (pinnedInput && typeof savedDraft.pinned === "boolean" && savedDraft.pinned !== pinnedInput.checked)
        );
        if (differs) {
          draftBar.hidden = false;
          draftRestoreBtn.addEventListener("click", () => {
            if (titleInput && typeof savedDraft.title === "string") titleInput.value = savedDraft.title;
            if (typeof savedDraft.content === "string") textarea.value = savedDraft.content;
            if (tagsInput && typeof savedDraft.tags === "string") tagsInput.value = savedDraft.tags;
            if (slugInput && typeof savedDraft.slug === "string") slugInput.value = savedDraft.slug;
            if (summaryInput && typeof savedDraft.summary === "string") summaryInput.value = savedDraft.summary;
            if (typeof savedDraft.visibility === "string") {
              visInputs.forEach((r) => { r.checked = (r.value === savedDraft.visibility); });
            }
            if (pinnedInput && typeof savedDraft.pinned === "boolean") pinnedInput.checked = savedDraft.pinned;
            dirty = true;
            draftBar.hidden = true;
            if (saveStatus) {
              saveStatus.textContent = "已恢复草稿（未保存）";
              saveStatus.className = "save-status is-dirty";
            }
            try { sessionStorage.removeItem(draftKey); } catch (_) {}
          });
          draftDiscardBtn.addEventListener("click", () => {
            draftBar.hidden = true;
            try { sessionStorage.removeItem(draftKey); } catch (_) {}
          });
        } else {
          sessionStorage.removeItem(draftKey);
        }
      }
    } catch (_) {}
  }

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
    // Stash complete draft in tab-scoped sessionStorage so a failed/413/expired submit can be recovered via Back.
    try {
      sessionStorage.setItem(draftKey, JSON.stringify({
        title: titleInput ? titleInput.value : "",
        slug: slugInput ? slugInput.value : "",
        tags: tagsInput ? tagsInput.value : "",
        summary: summaryInput ? summaryInput.value : "",
        visibility: getVisValue(),
        pinned: pinnedInput ? pinnedInput.checked : false,
        content: textarea.value,
        ts: Date.now()
      }));
      sessionStorage.setItem(DRAFT_LAST_KEY, draftKey);
    } catch (_) {}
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
      if (typeof form.requestSubmit === "function") {
        if (saveStayBtn) {
          form.requestSubmit(saveStayBtn);
        } else {
          form.requestSubmit();
        }
      } else if (saveStayBtn) {
        saveStayBtn.click();
      } else {
        form.submit();
      }
    }
  });

  if (copyDraftBtn) {
    copyDraftBtn.addEventListener("click", () => {
      copyWithFeedback(copyDraftBtn, textarea.value, "已复制正文", "复制失败");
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
      const selectedText = val.slice(start, end);
      textarea.value = val.slice(0, start) + text + val.slice(end);
      if (document.activeElement === textarea) {
        const pos = start + text.length;
        textarea.selectionStart = textarea.selectionEnd = pos;
      }
      dirty = true;
      return selectedText;
    };
    const replaceToken = (token, replacement, fallbackAppend) => {
      const idx = textarea.value.indexOf(token);
      if (idx === -1) {
        if (fallbackAppend && replacement) {
          const sep = textarea.value && !textarea.value.endsWith("\n") ? "\n" : "";
          textarea.value = textarea.value + sep + replacement + "\n";
          dirty = true;
        }
        return false;
      }
      const hadFocus = document.activeElement === textarea;
      const oldSel = textarea.selectionStart || 0;
      textarea.value = textarea.value.slice(0, idx) + replacement + textarea.value.slice(idx + token.length);
      if (hadFocus) {
        const pos = oldSel >= idx && oldSel <= idx + token.length ? idx + replacement.length : oldSel + (oldSel > idx ? replacement.length - token.length : 0);
        textarea.selectionStart = textarea.selectionEnd = Math.max(0, pos);
      }
      dirty = true;
      return true;
    };

    const uploadLabelEl = uploadBtn.querySelector(".upload-btn-label");
    const setUploadBtnLabel = (txt) => {
      if (uploadLabelEl) {
        uploadLabelEl.textContent = txt;
      } else {
        uploadBtn.textContent = txt;
      }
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
      const convertible = isConvertibleToWebP(file);
      if ((!convertible && file.size > MAX_UPLOAD_BYTES) || file.size > MAX_RAW_CONVERT_BYTES) {
        window.alert(convertible ? "原图过大（请控制在 30 MB 以内，转 WebP 后不超过 10 MB）。" : "图片过大（最大支持 10 MB）。");
        return;
      }
      if (isPrivateSelected()) {
        const ok = window.confirm("当前文章为「私密」状态，上传到 NodeImage 将生成公网可访问直链。确认继续上传？");
        if (!ok) return;
      }

      uploading = true;
      uploadBtn.disabled = true;
      const wasDirty = dirty;
      const origLabel = uploadLabelEl ? uploadLabelEl.textContent : uploadBtn.textContent;
      setUploadBtnLabel("上传中…");
      if (saveStatus) {
        saveStatus.textContent = "上传图片中…";
        saveStatus.className = "save-status";
      }

      const placeholder = "![上传图片中…](uploading-" + Date.now() + ")";
      const savedSelection = insertAtCursor(placeholder);

      try {
        const prepared = await maybeConvertToWebP(file);
        if (prepared.file.size > MAX_UPLOAD_BYTES) {
          if (replaceToken(placeholder, savedSelection, false)) dirty = wasDirty;
          window.alert("转码后图片仍超过 10 MB，请压缩后再试。");
          if (saveStatus) {
            saveStatus.textContent = "图片过大";
            saveStatus.className = "save-status is-warn";
          }
          return;
        }
        const fd = new FormData();
        fd.append("image", prepared.file, prepared.name);
        const res = await fetch("/upload-image", {
          method: "POST",
          headers: { "X-CSRF-Token": csrfInput.value },
          body: fd
        });
        let data = {};
        try { data = await res.json(); } catch (_) {}
        if (!res.ok || !data.url) {
          if (replaceToken(placeholder, savedSelection, false)) dirty = wasDirty;
          window.alert("上传失败：" + (data.error || ("HTTP " + res.status)));
          if (saveStatus) {
            saveStatus.textContent = "上传失败";
            saveStatus.className = "save-status is-warn";
          }
          return;
        }
        const md = "![" + sanitizeAlt(file.name) + "](" + data.url + ")";
        const replaced = replaceToken(placeholder, md, false);
        if (saveStatus) {
          saveStatus.textContent = replaced ? "未保存" : "图片已上传（占位符已删，未重复插入）";
          saveStatus.className = "save-status is-dirty";
        }
      } catch (_) {
        if (replaceToken(placeholder, savedSelection, false)) dirty = wasDirty;
        window.alert("上传请求异常，请检查网络后重试。");
        if (saveStatus) {
          saveStatus.textContent = "上传异常";
          saveStatus.className = "save-status is-warn";
        }
      } finally {
        uploading = false;
        uploadBtn.disabled = false;
        setUploadBtnLabel(origLabel);
        fileInput.value = "";
      }
    };

    uploadBtn.addEventListener("click", () => {
      if (uploading) return;
      // Switch back to Markdown edit mode if currently in preview so inserted image is visible immediately
      const editTab = document.getElementById("tab-edit");
      if (editTab && !editTab.classList.contains("active")) {
        editTab.click();
      }
      fileInput.value = "";
      fileInput.click();
    });
    fileInput.addEventListener("change", () => {
      if (fileInput.files && fileInput.files[0]) {
        uploadImageFile(fileInput.files[0]);
      }
    });
    textarea.addEventListener("paste", (e) => {
      const items = e.clipboardData && e.clipboardData.items;
      if (!items) return;
      for (let i = 0; i < items.length; i++) {
        const it = items[i];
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
      if (tabEdit.classList.contains("active")) return;
      if (previewCtrl) {
        previewCtrl.abort();
        previewCtrl = null;
      }
      previewScroll = previewPane.scrollTop;
      tabEdit.classList.add("active");
      tabEdit.setAttribute("aria-selected", "true");
      tabPreview.classList.remove("active");
      tabPreview.setAttribute("aria-selected", "false");
      textarea.hidden = false;
      previewPane.hidden = true;
      textarea.scrollTop = editScroll;
    });

    tabPreview.addEventListener("click", async () => {
      if (tabPreview.classList.contains("active")) return;
      editScroll = textarea.scrollTop;
      tabPreview.classList.add("active");
      tabPreview.setAttribute("aria-selected", "true");
      tabEdit.classList.remove("active");
      tabEdit.setAttribute("aria-selected", "false");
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
        enhanceTables(previewPane);
        previewPane.scrollTop = previewScroll;
      } catch (err) {
        if (err && err.name === "AbortError") return;
        previewPane.textContent = "预览请求异常";
      }
    });
  }
})();
