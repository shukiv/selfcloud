// SPDX-License-Identifier: AGPL-3.0-or-later

// The offline page's words, in the languages the interface has (decision 65). The page is cached by the service worker and
// cannot load the interface's catalogues, so its few strings live here. Each is in the language's own script. Below the words,
// the page lists the signed-in person's files kept on this device (decision 280), through the same rules the worker applies
// (offline-rules.js), and plays or opens them through the worker's /offline/{id} path.
(function () {
  var STRINGS = {
    en: {
      title: "You are offline", body: "Check the connection, then try again.", retry: "Retry",
      kept: "Kept on this device", play: "Play", open: "Open", openWhenOnline: "Open when online",
    },
    es: {
      title: "Sin conexión", body: "Revisa la conexión y vuelve a intentarlo.", retry: "Reintentar",
      kept: "Guardado en este dispositivo", play: "Reproducir", open: "Abrir", openWhenOnline: "Abrir cuando haya conexión",
    },
    fr: {
      title: "Vous êtes hors ligne", body: "Vérifiez la connexion, puis réessayez.", retry: "Réessayer",
      kept: "Conservé sur cet appareil", play: "Lire", open: "Ouvrir", openWhenOnline: "Ouvrir avec une connexion",
    },
    pt: {
      title: "Está offline", body: "Verifique a ligação e tente novamente.", retry: "Tentar novamente",
      kept: "Guardado neste dispositivo", play: "Reproduzir", open: "Abrir", openWhenOnline: "Abrir quando houver ligação",
    },
    ru: {
      title: "Нет подключения", body: "Проверьте соединение и попробуйте ещё раз.", retry: "Повторить",
      kept: "Сохранено на этом устройстве", play: "Воспроизвести", open: "Открыть", openWhenOnline: "Открыть при подключении",
    },
    he: {
      title: "אין חיבור", body: "בדקו את החיבור ונסו שוב.", retry: "נסו שוב",
      kept: "נשמר במכשיר זה", play: "הפעל", open: "פתח", openWhenOnline: "פתח כשיש חיבור",
    },
    ar: {
      title: "أنت غير متصل", body: "تحقق من الاتصال ثم حاول مرة أخرى.", retry: "إعادة المحاولة",
      kept: "محفوظ على هذا الجهاز", play: "تشغيل", open: "فتح", openWhenOnline: "فتح عند الاتصال",
    },
  };

  // The language is the one the person chose in the app, else the browser's, else English.
  var lang = null;
  try {
    lang = window.localStorage.getItem("selfcloud.lang");
  } catch (err) {
    lang = null;
  }
  lang = String(lang || navigator.language || "en").toLowerCase().split("-")[0];
  if (!Object.prototype.hasOwnProperty.call(STRINGS, lang)) lang = "en";

  var words = STRINGS[lang];
  document.documentElement.lang = lang;
  document.documentElement.dir = lang === "he" || lang === "ar" ? "rtl" : "ltr";
  document.getElementById("title").textContent = words.title;
  document.getElementById("body").textContent = words.body;
  document.getElementById("retry").textContent = words.retry;

  // read waits for one IndexedDB request.
  function read(request) {
    return new Promise(function (resolve, reject) {
      request.onsuccess = function () { resolve(request.result); };
      request.onerror = function () { reject(request.error); };
    });
  }

  // openReadonly opens the worker's database without ever creating it: an upgrade is aborted. The version is not named, so a
  // store that moves to a newer schema is read as it is, not pinned to this version. A browser without IndexedDB, a missing
  // database and a missing current record all leave the list empty.
  function openReadonly() {
    return new Promise(function (resolve, reject) {
      if (!("indexedDB" in window) || !window.indexedDB) {
        reject(new Error("no indexedDB"));
        return;
      }
      var open = window.indexedDB.open("selfcloud-offline");
      open.onupgradeneeded = function () {
        try { open.transaction.abort(); } catch (err) { /* already aborted */ }
      };
      open.onsuccess = function () { resolve(open.result); };
      open.onerror = function () { reject(open.error || new Error("open failed")); };
    });
  }

  // keptRows reads the current person and their copies, and returns the copies the worker would serve, by name. Anything
  // missing or broken gives no rows, so the page never guesses an owner or lists another person's files.
  function keptRows() {
    var rules = self.selfcloudOffline;
    if (!rules || typeof rules.servable !== "function") return Promise.resolve([]);
    var db = null;
    return openReadonly().then(function (opened) {
      db = opened;
      var tx = db.transaction(["meta", "files"], "readonly");
      return read(tx.objectStore("meta").get("current")).then(function (current) {
        if (!current) return [];
        return read(tx.objectStore("files").getAll()).then(function (all) {
          var now = Date.now();
          var rows = [];
          for (var i = 0; i < all.length; i++) {
            var row = all[i];
            if (!row || typeof row.id !== "string" || !/^[a-z0-9_]+$/.test(row.id)) continue;
            if (!rules.servable(row, current, row.id, now)) continue;
            rows.push(row);
          }
          rows.sort(function (a, b) { return String(a.name).localeCompare(String(b.name)); });
          return rows;
        });
      });
    }).catch(function () {
      return [];
    }).then(function (rows) {
      if (db) db.close();
      return rows;
    });
  }

  // sizeLabel writes a size as B, KB, MB or GB, 1024-based, with one decimal below ten of a unit.
  function sizeLabel(size) {
    var units = ["B", "KB", "MB", "GB"];
    var value = size;
    var unit = 0;
    while (value >= 1024 && unit < units.length - 1) {
      value /= 1024;
      unit += 1;
    }
    if (unit === 0) return value + " " + units[unit];
    return (value < 10 ? value.toFixed(1) : String(Math.round(value))) + " " + units[unit];
  }

  function playFile(row, player) {
    var media = document.createElement(String(row.mime).indexOf("video/") === 0 ? "video" : "audio");
    media.controls = true;
    media.src = "/offline/" + row.id;
    player.replaceChildren(media);
    var started = media.play();
    if (started && typeof started.catch === "function") started.catch(function () { /* the person can press play in the controls */ });
  }

  function actionFor(row, player) {
    if (row.mime === "application/epub+zip") {
      var note = document.createElement("span");
      note.className = "kept-note";
      note.textContent = words.openWhenOnline;
      return note;
    }
    if (row.mime === "application/pdf") {
      var link = document.createElement("a");
      link.className = "kept-action";
      link.href = "/offline/" + row.id;
      link.textContent = words.open;
      return link;
    }
    var play = document.createElement("button");
    play.type = "button";
    play.className = "kept-action";
    play.textContent = words.play;
    play.addEventListener("click", function () { playFile(row, player); });
    return play;
  }

  function rowFor(row, player) {
    var item = document.createElement("li");
    item.className = "kept-row";
    var label = document.createElement("span");
    label.className = "kept-file";
    var name = document.createElement("span");
    name.className = "kept-name";
    name.dir = "auto";
    name.textContent = String(row.name);
    var size = document.createElement("span");
    size.className = "kept-size";
    size.textContent = sizeLabel(row.size);
    label.appendChild(name);
    label.appendChild(size);
    item.appendChild(label);
    item.appendChild(actionFor(row, player));
    return item;
  }

  // render lists what the worker would serve, or leaves the page as it is when the list is empty.
  function render() {
    var section = document.getElementById("kept");
    var list = document.getElementById("kept-list");
    var heading = document.getElementById("kept-title");
    var player = document.getElementById("player");
    if (!section || !list || !heading || !player) return;
    keptRows().then(function (rows) {
      if (rows.length === 0) {
        section.hidden = true;
        return;
      }
      heading.textContent = words.kept;
      list.replaceChildren();
      for (var i = 0; i < rows.length; i++) list.appendChild(rowFor(rows[i], player));
      section.hidden = false;
    });
  }

  render();
})();
