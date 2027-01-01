(function () {
  "use strict";
  var token = null;
  try { token = sessionStorage.getItem("tinysonic.token"); } catch (e) {}
  if (!token) { location.replace("login"); return; }

  function $(id) { return document.getElementById(id); }
  function say(t) { $("notice").textContent = t; }
  function num(n) { return Number(n).toLocaleString(); }
  function hours(sec) {
    var h = Math.floor(sec / 3600), m = Math.round((sec % 3600) / 60);
    return h + " h " + m + " min";
  }
  function when(s) {
    if (!s) return "never";
    var d = new Date(s);
    return isNaN(d) ? s : d.toLocaleString();
  }
  async function api(method, path, body) {
    var opts = { method: method, headers: { "Authorization": "Bearer " + token } };
    if (body !== undefined) { opts.headers["Content-Type"] = "application/json"; opts.body = JSON.stringify(body); }
    var r = await fetch("api/" + path, opts);
    if (r.status === 401) {
      try { sessionStorage.removeItem("tinysonic.token"); } catch (e) {}
      location.replace("login");
      throw new Error("signed out");
    }
    var j = await r.json().catch(function () { return {}; });
    if (r.status === 403) { location.replace("account"); throw new Error("librarians only"); }
    if (!r.ok) throw new Error(j.message || j.error || ("HTTP " + r.status));
    return j;
  }

  var timer = null;
  function render(st) {
    $("songs").textContent = num(st.songs);
    $("albums").textContent = num(st.albums);
    $("artists").textContent = num(st.artists);
    $("duration").textContent = hours(st.duration);
    $("lastScan").textContent = when(st.lastScan);

    var b = st.bpm, total = Math.max(1, st.songs);
    $("bpmTag").textContent = num(b.tag);
    $("bpmCalc").textContent = num(b.calc);
    $("bpmMissing").textContent = num(b.missing);
    $("barTag").style.width = (100 * b.tag / total) + "%";
    $("barCalc").style.width = (100 * b.calc / total) + "%";

    var scanning = st.scan && st.scan.running;
    var job = st.job || {}, jobRunning = !!job.running;
    var busy = scanning || jobRunning;
    $("scanState").hidden = !scanning;
    if (scanning) $("scanState").textContent = "Scanning… " + num(st.scan.count) + " files read";

    var blocked = (st.scan && st.scan.blockedRemovals) || [];
    $("blocked").hidden = scanning || blocked.length === 0;
    $("blockedList").replaceChildren.apply($("blockedList"), blocked.map(function (b) {
      var li = document.createElement("li");
      li.textContent = b.folder + ": " + num(b.missing) + " of " + num(b.known) + " songs are missing";
      return li;
    }));
    $("confirmRemovals").disabled = busy;

    var ff = st.ffmpeg || {};
    $("ffmpegWarn").hidden = !!ff.available;
    if (!ff.available) $("ffmpegWarn").textContent = "BPM calculation is unavailable: " + (ff.reason || "ffmpeg not found") + ".";
    $("scan").disabled = busy;
    $("bpmMissingBtn").disabled = busy || !ff.available || b.missing === 0;
    $("bpmAllBtn").disabled = busy || !ff.available;

    $("job").hidden = !jobRunning;
    if (jobRunning) {
      $("jobBar").max = Math.max(1, job.total);
      $("jobBar").value = job.done;
      $("jobText").textContent = num(job.done) + " of " + num(job.total) + " tracks analysed, " +
        num(job.updated) + " stored, " + num(job.failed) + " failed";
    }
    $("jobDetail").hidden = !jobRunning;
    if (jobRunning) {
      var detail = num(job.pending) + " pending, " + job.songsPerMinute + " songs/min";
      if (job.current) detail += ", current " + job.current;
      if (job.lastError) detail += ". Last error: " + job.lastError;
      $("jobDetail").textContent = detail;
    }
    $("jobLast").hidden = jobRunning || !job.kind;
    if (!jobRunning && job.kind) {
      var label = {all: "recalculate", missing: "missing", recalc: "recalculate analysis", pending: "analysis after scan"}[job.mode] || job.mode;
      $("jobLast").textContent = "Last run (" + label + "), finished " +
        when(job.finishedAt) + ": " + num(job.updated) + " stored, " + num(job.failed) + " failed" +
        (job.error ? " — " + job.error : "") + ".";
    }

    var failedSongs = st.failedSongs || 0;
    $("failed").hidden = failedSongs === 0;
    if (failedSongs !== shownFailed) {
      shownFailed = failedSongs;
      loadFailed();
    }

    schedule(busy ? 5000 : 30000);
  }

  // Only one poll is pending, and none while the tab is hidden: a hidden page
  // polls nothing, and showing it again refreshes at once (see below).
  function schedule(ms) {
    clearTimeout(timer);
    timer = null;
    if (!document.hidden) timer = setTimeout(refresh, ms);
  }

  // The failed list is loaded when its count changes, not on every poll.
  var shownFailed = -1, listed = [];
  async function loadFailed() {
    try {
      var res = await api("GET", "library/analysis/failed?limit=200");
      listed = res.songs || [];
      $("failedCount").textContent = num(res.total) + " track" + (res.total === 1 ? "" : "s") + " failed.";
      var body = $("failedBody");
      while (body.firstChild) body.removeChild(body.firstChild);
      listed.forEach(function (row) {
        var tr = document.createElement("tr");
        var track = document.createElement("td");
        track.textContent = row.artist + " — " + row.title;
        var tool = document.createElement("td");
        tool.textContent = row.tool;
        var msg = document.createElement("td");
        msg.className = "err";
        msg.textContent = row.error;
        var actCell = document.createElement("td");
        var btn = document.createElement("button");
        btn.className = "secondary";
        btn.textContent = "Retry";
        btn.addEventListener("click", function () {
          act(function () { return api("POST", "library/analysis", { ids: [row.id] }); }, "Retrying " + row.title + ".");
        });
        actCell.appendChild(btn);
        tr.append(track, tool, msg, actCell);
        body.appendChild(tr);
      });
      $("retryFailed").disabled = listed.length === 0;
    } catch (e) { say(e.message); }
  }
  async function refresh() {
    try { render(await api("GET", "library/stats")); }
    catch (e) { say(e.message); schedule(10000); }
  }
  async function act(fn, msg) {
    try { await fn(); say(msg); } catch (e) { say(e.message); }
    refresh();
  }

  $("scan").addEventListener("click", function () {
    act(function () { return api("POST", "library/scan"); }, "Rescan started.");
  });
  $("confirmRemovals").addEventListener("click", function () {
    if (!confirm("Remove the missing songs from the library? Their stars, playlist entries and analysis are deleted for every user. This cannot be undone.")) return;
    act(function () { return api("POST", "library/scan", { confirmRemovals: true }); }, "Rescan started; missing songs are removed.");
  });
  $("bpmMissingBtn").addEventListener("click", function () {
    act(function () { return api("POST", "library/bpm", { mode: "missing" }); }, "Calculating missing BPM.");
  });
  $("bpmAllBtn").addEventListener("click", function () {
    if (!confirm("Recalculate every calculated BPM and fill in missing ones? Values from file tags are kept. This takes about a second per track.")) return;
    act(function () { return api("POST", "library/bpm", { mode: "all" }); }, "Recalculating BPM.");
  });
  $("retryFailed").addEventListener("click", function () {
    var ids = listed.map(function (r) { return r.id; });
    if (ids.length === 0) return;
    act(function () { return api("POST", "library/analysis", { ids: ids }); }, "Retrying " + ids.length + " tracks.");
  });
  $("stop").addEventListener("click", function () {
    act(function () { return api("POST", "library/jobs/cancel"); }, "Stopping after the current track.");
  });
  // ── Duplicates ──
  function el(tag, text, cls) {
    var e = document.createElement(tag);
    if (text !== undefined) e.textContent = text;
    if (cls) e.className = cls;
    return e;
  }
  function size(b) { return (b / 1048576).toFixed(1) + " MB"; }
  function length(sec) { return Math.floor(sec / 60) + ":" + String(sec % 60).padStart(2, "0"); }
  function describe(s) {
    return [s.suffix.toUpperCase(), s.bitRate + " kbps", size(s.size), length(s.duration)].join(", ");
  }

  var dups = [], dupsShown = 0;
  async function loadDups() {
    $("loadDups").disabled = true;
    try {
      var res = await api("GET", "duplicates?include=songs");
      $("dupCount").hidden = false;
      if (!res.computedAt) {
        $("dupCount").textContent = "Searching for duplicates. This can take a minute.";
        setTimeout(loadDups, 5000);
        return;
      }
      dups = res.groups;
      $("dupCount").textContent = res.fingerprints === 0 ? "No song has a fingerprint yet, so there is nothing to compare." :
        num(dups.length) + (dups.length === 1 ? " group" : " groups") + " among " + num(res.fingerprints) + " songs with a fingerprint.";
      $("dupGroups").replaceChildren();
      dupsShown = 0;
      moreDups();
      $("loadDups").textContent = "Reload";
    } catch (e) { say(e.message); }
    $("loadDups").disabled = false;
  }
  function moreDups() {
    dups.slice(dupsShown, dupsShown + 20).forEach(function (g) {
      $("dupGroups").appendChild(group(g, dupsShown++));
    });
    $("moreDups").hidden = dupsShown >= dups.length;
  }
  // group shows one group: a choice of the song to keep, the others are merged
  // unless they are unticked.
  function group(g, n) {
    var box = el("fieldset", undefined, "dup");
    box.appendChild(el("legend", g.songs[0].artist + " — " + g.songs[0].title));
    box.appendChild(el("p", g.sameAudio ? "Identical audio, only the tags can differ." :
      "The same recording in different encodings; similarity " + Math.round(100 * g.similarity) + " %."));
    var rows = g.songs.map(function (s) {
      var keep = el("input"), merge = el("input"), a = el("label"), b = el("label");
      keep.type = "radio"; keep.name = "keep" + n;
      merge.type = "checkbox"; merge.checked = true;
      a.append(keep, " Keep: " + s.title + ", " + s.album);
      a.append(el("small", describe(s)), el("small", s.path));
      b.append(merge, " Merge this copy into the kept song");
      box.append(a, b);
      return { song: s, keep: keep, merge: merge, mergeLabel: b };
    });
    var btn = el("button", "Merge");
    btn.disabled = true;
    function update() {
      var kept = rows.some(function (r) { return r.keep.checked; });
      rows.forEach(function (r) { r.mergeLabel.hidden = !kept || r.keep.checked; });
      btn.disabled = !kept || !rows.some(function (r) { return !r.keep.checked && r.merge.checked; });
    }
    box.addEventListener("change", update);
    update();
    btn.addEventListener("click", async function () {
      var body = { keep: "", merge: [], dryRun: true };
      rows.forEach(function (r) {
        if (r.keep.checked) body.keep = r.song.id;
        else if (r.merge.checked) body.merge.push(r.song.id);
      });
      btn.disabled = true;
      try {
        var plan = (await api("POST", "duplicates/merge", body)).result;
        if (!confirm(effects(plan) + "\n\nMerging cannot be undone, except from a backup of the database.")) { update(); return; }
        body.dryRun = false;
        var done = (await api("POST", "duplicates/merge", body)).result;
        $("mergeResult").hidden = false;
        $("mergeText").textContent = "Merged. These files are hidden now and can be deleted:";
        $("mergeFiles").replaceChildren.apply($("mergeFiles"), done.merged.map(function (m) { return el("li", m.path); }));
        say("Merged " + done.merged.length + (done.merged.length === 1 ? " copy." : " copies."));
        box.remove();
        if (!$("hiddenTable").hidden) loadHidden();
        refresh();
      } catch (e) { say(e.message); update(); }
    });
    box.appendChild(btn);
    return box;
  }
  function effects(r) {
    var lines = ["Merge " + r.merged.length + (r.merged.length === 1 ? " copy" : " copies") + " into the kept song?", "",
      "For all users this moves " + [r.stars + " stars", r.playlistEntries + " entries in " + r.playlists + " playlists", r.plays + " plays",
        r.skips + " skips", r.ratings + " ratings", r.tappedBpm + " tapped tempos", r.bookmarks + " bookmarks"].join(", ") + "."];
    if (r.playlistsWithBoth) lines.push(r.playlistsWithBoth + " playlists hold several of these songs. They will hold the kept song several times.");
    if (r.starsLost) lines.push(r.starsLost + " stars of albums or artists are lost, because nothing of these is left.");
    return lines.join("\n");
  }
  async function loadHidden() {
    try {
      var list = (await api("GET", "duplicates/hidden")).songs;
      $("hiddenCount").hidden = false;
      $("hiddenCount").textContent = num(list.length) + (list.length === 1 ? " hidden copy." : " hidden copies.");
      $("hiddenTable").hidden = list.length === 0;
      $("hiddenBody").replaceChildren.apply($("hiddenBody"), list.map(function (s) {
        var tr = el("tr"), copy = el("td", s.artist + " — " + s.title + ", " + s.album), kept = el("td"), cell = el("td");
        copy.append(el("small", describe(s)), el("small", s.path));
        kept.append(el("small", s.keptPath));
        var btn = el("button", "Show again", "secondary");
        btn.addEventListener("click", async function () {
          if (!confirm("Show this copy as a song again? It starts without stars, plays and ratings; what was merged stays with the kept song.")) return;
          btn.disabled = true;
          try { await api("POST", "duplicates/show", { id: s.id }); say(s.title + " is in the library again."); } catch (e) { say(e.message); }
          loadHidden();
          refresh();
        });
        cell.appendChild(btn);
        tr.append(copy, kept, cell);
        return tr;
      }));
    } catch (e) { say(e.message); }
  }
  $("loadDups").addEventListener("click", loadDups);
  $("moreDups").addEventListener("click", moreDups);
  $("loadHidden").addEventListener("click", loadHidden);

  document.addEventListener("visibilitychange", function () {
    if (!document.hidden) refresh();
  });
  refresh();
})();
