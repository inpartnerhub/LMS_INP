(function () {
  var nodes = document.querySelectorAll("[data-expires-at]");
  var form = document.querySelector("[data-attempt-form]");
  if (!nodes.length && !form) return;

  var submitting = false;
  // Autosave state machine. revision bumps on every answer change;
  // savedRevision is the newest revision the server acknowledged. A
  // single in-flight request is enforced: overlapping saves could land
  // out of order and an older payload would overwrite newer answers
  // (the server replaces the whole draft set per save).
  var revision = 0;
  var savedRevision = 0;
  // The server refused the last save (session ended, or an old token).
  var refused = false;
  // Newest revision known to be saved before a beacon went out, or null. The
  // outcome of a beacon is never known, so it is checked when the page is back.
  var beforeBeacon = null;
  var inFlight = false;
  var inFlightRevision = 0;
  var abortInFlight = null;
  var saveTimer = null;
  var retryTimer = null;
  var statusEl = form ? form.querySelector("[data-autosave-status]") : null;

  function setStatus(text) {
    if (statusEl) statusEl.textContent = text;
  }

  function showSessionEnded() {
    if (!statusEl) return;
    statusEl.textContent = "Sesi Anda berakhir, jawaban terakhir belum tersimpan. Biarkan halaman ini terbuka, lalu ";
    var link = document.createElement("a");
    link.setAttribute("href", "/login");
    link.setAttribute("target", "_blank");
    link.setAttribute("rel", "noopener");
    link.setAttribute("class", "font-semibold underline");
    link.textContent = "masuk lagi di tab baru";
    statusEl.appendChild(link);
    statusEl.appendChild(document.createTextNode("."));
  }

  // A save is refused when the session ended, and still after logging in
  // again in another tab, because the form carries the old session's token.
  // Read this page again: the login page means the session is gone, the quiz
  // page brings the new token, so the answers here are saved without a reload.
  function recoverSession() {
    fetch(window.location.href, {
      credentials: "same-origin",
      headers: { "X-Requested-With": "fetch" }
    })
      .then(function (res) {
        if (res.redirected && /\/result$/.test(new URL(res.url).pathname)) {
          setStatus("Percobaan ini sudah ditutup. Muat ulang halaman untuk melihat hasilnya.");
          return;
        }
        if (res.redirected) {
          showSessionEnded();
          scheduleRetry();
          return;
        }
        if (!res.ok) {
          setStatus("Jawaban tidak dapat disimpan karena akses Anda ke asesmen ini berubah. Hubungi instruktur.");
          return;
        }
        return res.text().then(function (html) {
          var fresh = new DOMParser()
            .parseFromString(html, "text/html")
            .querySelector('[data-attempt-form] input[name="csrf_token"]');
          var field = form.querySelector('input[name="csrf_token"]');
          if (fresh && field && fresh.getAttribute("value") !== field.value) {
            field.value = fresh.getAttribute("value");
            refused = false;
            autosave();
            return;
          }
          setStatus("Jawaban belum dapat disimpan. Mencoba lagi…");
          scheduleRetry();
        });
      })
      .catch(connectionFailed);
  }

  function connectionFailed() {
    setStatus("Gagal menyimpan otomatis. Periksa koneksi Anda.");
    scheduleRetry();
  }

  function isDirty() {
    return revision > savedRevision;
  }

  function autosave() {
    if (!form || submitting || inFlight || !isDirty()) return;
    var url = form.getAttribute("data-autosave-url");
    if (!url || typeof fetch !== "function") return;
    inFlight = true;
    inFlightRevision = revision;
    setStatus("Menyimpan jawaban…");
    var controller =
      typeof AbortController === "function" ? new AbortController() : null;
    abortInFlight = controller
      ? function () {
          controller.abort();
        }
      : null;
    fetch(url, {
      method: "POST",
      body: new FormData(form),
      credentials: "same-origin",
      keepalive: true,
      signal: controller ? controller.signal : undefined,
      headers: { "X-Requested-With": "fetch" }
    })
      .then(function (res) {
        inFlight = false;
        abortInFlight = null;
        if (res.redirected || res.status === 401 || res.status === 403) {
          refused = true;
          recoverSession();
        } else if (res.ok) {
          refused = false;
          if (inFlightRevision > savedRevision) {
            savedRevision = inFlightRevision;
          }
          if (isDirty()) {
            // Answers changed while saving: persist the newer set now
            // instead of waiting for the next debounce/interval.
            autosave();
          } else {
            setStatus("Jawaban tersimpan otomatis.");
          }
        } else if (res.status === 410) {
          setStatus("Waktu pengerjaan telah habis.");
        } else if (res.status === 409) {
          setStatus("Percobaan ini sudah ditutup. Muat ulang halaman untuk melihat hasilnya.");
        } else {
          setStatus("Server belum dapat menyimpan jawaban. Mencoba lagi…");
          scheduleRetry();
        }
      })
      .catch(function () {
        inFlight = false;
        abortInFlight = null;
        // Intentional abort from flushAutosave (beacon carries the
        // newer answers) or a real submit: not a save failure.
        if (submitting || !isDirty()) return;
        connectionFailed();
      });
  }

  function scheduleRetry() {
    if (retryTimer || submitting) return;
    retryTimer = setTimeout(function () {
      retryTimer = null;
      autosave();
    }, 5000);
  }

  function scheduleAutosave() {
    revision += 1;
    setStatus("Jawaban belum tersimpan…");
    if (saveTimer) clearTimeout(saveTimer);
    saveTimer = setTimeout(autosave, 800);
  }

  // Last-chance flush when the page is being hidden or unloaded
  // (mobile tab kill, navigation): sendBeacon survives unload. If a
  // save is in flight with an older revision, abort it first so it
  // cannot land after the beacon and overwrite the newer answers.
  // After a refused save a beacon would be refused too: the answers stay
  // unsaved here, so the retry and the leave warning keep working.
  function flushAutosave() {
    if (!form || submitting || refused || !isDirty()) return;
    var url = form.getAttribute("data-autosave-url");
    if (!url) return;
    if (inFlight && inFlightRevision >= revision) return;
    if (inFlight && abortInFlight) abortInFlight();
    inFlight = false;
    abortInFlight = null;
    var sent = false;
    if (typeof navigator !== "undefined" && navigator.sendBeacon) {
      sent = navigator.sendBeacon(url, new FormData(form));
    }
    if (!sent && typeof fetch === "function") {
      // keepalive fetch usually survives unload, but only a queued
      // beacon counts as saved: on visibility-hidden the page may come
      // back, and a failed fetch must still retry.
      var sentRevision = revision;
      fetch(url, {
        method: "POST",
        body: new FormData(form),
        credentials: "same-origin",
        keepalive: true,
        headers: { "X-Requested-With": "fetch" }
      })
        .then(function (res) {
          if (res.ok && !res.redirected && sentRevision > savedRevision) {
            savedRevision = sentRevision;
          }
        })
        .catch(function () {});
      return;
    }
    if (sent) {
      if (beforeBeacon === null) beforeBeacon = savedRevision;
      savedRevision = revision;
    }
  }

  // The page is in view again, for example after logging in in another tab:
  // save again whatever only a beacon carried, and do not wait for a timer.
  function resumeAutosave() {
    if (beforeBeacon !== null) {
      savedRevision = beforeBeacon;
      beforeBeacon = null;
    }
    autosave();
  }

  if (form) {
    form.addEventListener("change", scheduleAutosave);
    setInterval(autosave, 15000);
    form.addEventListener("submit", function (ev) {
      // submitting is already true when the deadline sends the form itself.
      if (!submitting) {
        var unanswered = 0;
        form.querySelectorAll('[role="radiogroup"]').forEach(function (group) {
          if (!group.querySelector("input:checked")) unanswered += 1;
        });
        if (unanswered && !window.confirm(unanswered + " soal belum dijawab dan akan dinilai salah. Kirim sekarang?")) {
          ev.preventDefault();
          return;
        }
      }
      submitting = true;
      if (saveTimer) clearTimeout(saveTimer);
      if (retryTimer) clearTimeout(retryTimer);
    });
    var leave = form.querySelector("[data-leave-confirm]");
    if (leave) {
      leave.addEventListener("click", function (ev) {
        if (!window.confirm("Keluar dari pengerjaan? Jawaban yang sudah dipilih tersimpan otomatis dan percobaan tetap berjalan sampai batas waktu.")) {
          ev.preventDefault();
        } else {
          flushAutosave();
          submitting = true;
        }
      });
    }
    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "hidden") flushAutosave();
      else resumeAutosave();
    });
    window.addEventListener("pagehide", flushAutosave);
    window.addEventListener("beforeunload", function (ev) {
      // Flush first; warn only when answers are still unsaved after
      // that (e.g. no sendBeacon/fetch), so a warning on every leave
      // does not train users to ignore it.
      flushAutosave();
      if (!submitting && isDirty()) {
        ev.preventDefault();
        ev.returnValue = "";
      }
    });
  }

  function formatRemaining(ms) {
    if (ms <= 0) return "Waktu habis";
    var totalSec = Math.floor(ms / 1000);
    var mins = Math.floor(totalSec / 60);
    var secs = totalSec % 60;
    return String(mins).padStart(2, "0") + ":" + String(secs).padStart(2, "0");
  }

  // Count down on the server's clock: a device clock that runs fast would
  // otherwise auto-submit early, and a slow one would promise time the server
  // will not grant. The offset is measured once, when the page loads.
  var clockOffset = 0;
  nodes.forEach(function (el) {
    var serverNow = Date.parse(el.getAttribute("data-server-now") || "");
    if (!Number.isNaN(serverNow)) clockOffset = serverNow - Date.now();
  });

  var autoSubmitted = false;
  function tick() {
    var now = Date.now() + clockOffset;
    var expired = false;
    nodes.forEach(function (el) {
      var target = Date.parse(el.getAttribute("data-expires-at") || "");
      if (Number.isNaN(target)) return;
      var rem = target - now;
      el.textContent = formatRemaining(rem);
      if (rem <= 0) {
        expired = true;
        el.classList.remove("badge-warning");
        el.classList.add("badge-error");
      }
      // Gentle pulse only in the final five minutes; the CSS animation
      // is neutralised under prefers-reduced-motion.
      el.classList.toggle("inp-timer-low", rem > 0 && rem <= 5 * 60 * 1000);
    });
    if (expired && form && !autoSubmitted && !submitting) {
      // Deadline reached: send whatever is currently selected. The server
      // remains the deadline authority and rejects a genuinely late submit.
      autoSubmitted = true;
      submitting = true;
      setStatus("Waktu habis. Mengirim jawaban…");
      if (typeof form.requestSubmit === "function") {
        form.requestSubmit();
      } else {
        form.submit();
      }
    }
  }

  tick();
  setInterval(tick, 1000);
})();
