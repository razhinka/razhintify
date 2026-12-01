package admin

const indexHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>razhintify — Web Library Studio</title>
<style>
  * { box-sizing: border-box; }
  body {
    margin: 0; padding: 16px;
    background: #f4f4f2; color: #000000;
    font-family: Verdana, Arial, Helvetica, sans-serif;
    font-size: 13px; line-height: 1.45;
  }
  a { color: #0000ee; }
  a:visited { color: #551a8b; }
  .page { max-width: 1120px; margin: 0 auto; }
  header { border-bottom: 2px solid #888888; padding-bottom: 10px; margin-bottom: 14px; }
  h1 { margin: 0 0 4px; font-size: 20px; }
  nav.tabs { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 10px; }
  .tab-btn {
    font-family: inherit; font-size: 12px; padding: 4px 12px; cursor: pointer;
    background: #e4e4e0; color: #0055aa; border: 1px solid #888888;
  }
  .tab-btn.active {
    background: #ffffff; color: #000000; font-weight: bold; border-bottom: 2px solid #000000;
  }
  fieldset { background: #ffffff; border: 1px solid #888888; padding: 12px 14px; margin: 0 0 14px; }
  legend { font-weight: bold; padding: 0 6px; }
  .grid-2 { display: grid; grid-template-columns: repeat(auto-fit, minmax(300px, 1fr)); gap: 14px; }
  .grid-3 { display: grid; grid-template-columns: repeat(auto-fit, minmax(260px, 1fr)); gap: 14px; }
  .toolbar {
    display: flex; flex-wrap: wrap; gap: 8px;
    align-items: center; justify-content: space-between; margin-bottom: 10px;
  }
  .search-wrap { flex: 1; min-width: 220px; display: flex; gap: 6px; }
  label.field { display: block; margin-bottom: 10px; }
  label.field span { display: block; font-weight: bold; font-size: 12px; margin-bottom: 3px; }
  input[type="text"], input[type="url"], input[type="number"], input[type="file"], select, textarea {
    width: 100%; padding: 4px 6px; font-family: inherit; font-size: 12px;
    border: 1px solid #888888; background: #ffffff; color: #000000;
  }
  button, .btn { font-family: inherit; font-size: 12px; padding: 4px 10px; cursor: pointer; }
  .btn-sm { padding: 2px 6px; font-size: 11px; }
  .btn-danger { color: #990000; }
  .table-wrap { overflow-x: auto; }
  table { width: 100%; border-collapse: collapse; background: #ffffff; font-size: 12px; }
  th { background: #e8e8e4; text-align: left; white-space: nowrap; }
  td { vertical-align: middle; }
  tbody tr:nth-child(even) { background: #fafaf8; }
  tbody tr:hover { background: #eef4ff; }
  .track-id-sub, .lcd-cell, #library-stats { font-family: "Courier New", Courier, monospace; font-size: 11px; }
  .muted { color: #555555; font-size: 12px; }
  .cover-thumb {
    width: 36px; height: 36px; border: 1px solid #888888; background: #f0f0ec;
    display: flex; align-items: center; justify-content: center; overflow: hidden;
  }
  .cover-thumb img { width: 100%; height: 100%; object-fit: cover; }
  .badge {
    display: inline-block; padding: 1px 5px; border: 1px solid #888888; background: #f0f0ec;
    font-family: "Courier New", Courier, monospace; font-size: 11px; text-transform: uppercase;
  }
  .badge-flac { background: #e6f4ea; border-color: #3a7d44; }
  .badge-gdrive { background: #e8f0fe; border-color: #0055aa; margin-left: 4px; }
  .star-btn { padding: 1px 6px; background: #ffffff; border: 1px solid #888888; }
  .star-btn.starred { background: #fff3cd; font-weight: bold; }
  .actions { display: flex; gap: 4px; flex-wrap: wrap; }
  .drop-zone { border: 1px dashed #888888; padding: 8px; margin-bottom: 10px; background: #fafaf8; }
  .drop-zone.dragover { background: #e8f0fe; border-color: #0055aa; }
  .playlist-card {
    border: 1px solid #cccccc; padding: 6px 8px; margin-bottom: 6px;
    display: flex; justify-content: space-between; align-items: center; gap: 8px; background: #fafaf8;
  }
  .track-checklist {
    max-height: 200px; overflow-y: auto; border: 1px solid #888888; padding: 6px 8px; background: #ffffff;
  }
  .track-check-item { display: flex; align-items: center; gap: 6px; padding: 2px 0; font-size: 12px; }
  .hidden { display: none !important; }
  .modal-backdrop {
    position: fixed; inset: 0; background: rgba(0, 0, 0, 0.45);
    display: flex; align-items: center; justify-content: center; padding: 16px; z-index: 50;
  }
  .modal { width: 100%; max-width: 520px; max-height: 90vh; overflow-y: auto; background: #f4f4f2; border: 2px solid #444444; }
  .modal-header {
    display: flex; justify-content: space-between; align-items: center;
    padding: 6px 10px; background: #0055aa; color: #ffffff;
  }
  .modal-header h3 { margin: 0; font-size: 13px; }
  .modal-body { padding: 12px 14px; background: #ffffff; }
  .toast {
    position: fixed; right: 16px; bottom: 16px; z-index: 60;
    padding: 8px 12px; border: 1px solid #444444; background: #ffffe1; color: #000000;
  }
  .toast.error { background: #fde8e8; border-color: #990000; color: #770000; }
  .toast.ok { background: #e8f5e9; border-color: #2e7d32; color: #1b5e20; }
  .drag-handle {
    cursor: grab; text-align: center; color: #666666; font-weight: bold;
    user-select: none; width: 28px; font-size: 14px; letter-spacing: 1px;
  }
  .drag-handle:active { cursor: grabbing; }
  tr.dragging { opacity: 0.45; background: #e8f0fe !important; }
  tr.drag-over-top td { border-top: 2px solid #0055aa; }
  tr.drag-over-bottom td { border-bottom: 2px solid #0055aa; }
  .view-switch { display: inline-flex; gap: 2px; }
  .view-btn.active { background: #ffffff; font-weight: bold; border: 2px solid #000000; }
  .albums-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(175px, 1fr));
    gap: 12px;
  }
  .album-tile {
    border: 1px solid #888888; background: #ffffff; cursor: pointer;
    display: flex; flex-direction: column;
  }
  .album-tile:hover { border-color: #0055aa; background: #eef4ff; }
  .album-tile-cover {
    width: 100%; aspect-ratio: 1 / 1; background: #f0f0ec;
    border-bottom: 1px solid #888888;
    display: flex; align-items: center; justify-content: center;
    overflow: hidden; font-size: 28px; color: #666666;
  }
  .album-tile-cover img { width: 100%; height: 100%; object-fit: cover; }
  .album-tile-meta { padding: 8px; }
  .album-tile-title { font-weight: bold; font-size: 12px; margin-bottom: 2px; word-break: break-word; }
  .album-tile-artist { font-size: 11px; color: #333333; margin-bottom: 4px; word-break: break-word; }
  .album-tile-sub { font-family: "Courier New", Courier, monospace; font-size: 11px; color: #555555; }
</style>
</head>
<body>
<div class="page">
  <header>
    <h1>razhintify — Web Library Studio</h1>
    <div class="muted">Audio library, metadata &amp; playlist manager</div>
    <nav class="tabs">
      <button type="button" class="tab-btn active" data-tab="library">Library</button>
      <button type="button" class="tab-btn" data-tab="import">Import</button>
      <button type="button" class="tab-btn" data-tab="albums">Albums</button>
      <button type="button" class="tab-btn" data-tab="playlists">Playlists</button>
    </nav>
  </header>

  <main>
    <!-- LIBRARY TAB -->
    <section id="tab-library" class="tab-view">
      <fieldset>
        <legend>Media Library</legend>
        <div class="toolbar">
          <div class="search-wrap">
            <input id="search-input" type="text" placeholder="Search by title, artist, or album...">
            <select id="album-filter" style="width:auto; min-width:160px;">
              <option value="">All Albums</option>
            </select>
            <button type="button" id="search-btn" class="btn">Search</button>
          </div>
          <div style="display:flex; gap:8px; align-items:center;">
            <span class="view-switch">
              <button type="button" id="view-tracks-btn" class="btn btn-sm view-btn active">Tracks</button>
              <button type="button" id="view-albums-btn" class="btn btn-sm view-btn">Albums</button>
            </span>
            <span id="library-stats" class="muted">0 tracks</span>
            <button type="button" id="refresh-btn" class="btn">Refresh</button>
          </div>
        </div>
        <div id="tracks-table-wrap" class="table-wrap">
          <table border="1" cellspacing="0" cellpadding="6">
            <thead>
              <tr>
                <th style="width:28px;" title="Drag to reorder"></th>
                <th>Art</th>
                <th>★</th>
                <th>Title</th>
                <th>Artist</th>
                <th>Album</th>
                <th>#</th>
                <th>Format</th>
                <th>Source</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody id="tracks-tbody">
              <tr><td colspan="10" class="muted">Loading library...</td></tr>
            </tbody>
          </table>
        </div>
        <div id="albums-grid" class="albums-grid hidden"></div>
        <input type="file" id="quick-album-cover-input" accept="image/*" class="hidden">
      </fieldset>
    </section>

    <!-- IMPORT TAB -->
    <section id="tab-import" class="tab-view hidden">
      <div class="grid-3">
        <fieldset>
          <legend>Import from URL</legend>
          <form id="form-import-url">
            <label class="field">
              <span>URL (YouTube / SoundCloud / Hitmos / Deezer)</span>
              <input type="url" name="url" required placeholder="https://www.youtube.com/watch?v=...">
            </label>
            <label class="field">
              <span>Title (optional)</span>
              <input type="text" name="title" placeholder="Track title">
            </label>
            <label class="field">
              <span>Artist (optional)</span>
              <input type="text" name="artist" placeholder="Artist name">
            </label>
            <label class="field">
              <span>Album (optional)</span>
              <input type="text" name="album" placeholder="Album name">
            </label>
            <button type="submit" class="btn">Fetch &amp; Import</button>
          </form>
        </fieldset>

        <fieldset>
          <legend>Upload Audio File</legend>
          <form id="form-import-file">
            <div id="file-drop-zone" class="drop-zone">
              <label class="field" style="margin-bottom:0;">
                <span>Audio File (.flac, .mp3, .m4a, .opus, .ogg, .wav)</span>
                <input id="single-file-input" type="file" name="file" accept=".flac,.mp3,.m4a,.opus,.ogg,.wav" required>
              </label>
            </div>
            <label class="field">
              <span>Title (optional)</span>
              <input type="text" name="title" placeholder="Derived from filename if empty">
            </label>
            <label class="field">
              <span>Artist (optional)</span>
              <input type="text" name="artist" placeholder="Unknown Artist">
            </label>
            <div class="grid-2" style="gap:10px;">
              <label class="field">
                <span>Album (optional)</span>
                <input type="text" name="album" placeholder="Album">
              </label>
              <label class="field">
                <span>Track #</span>
                <input type="number" name="track_number" min="0" placeholder="0">
              </label>
            </div>
            <button type="submit" class="btn">Upload Track</button>
          </form>
        </fieldset>

        <fieldset>
          <legend>Batch Import (.zip)</legend>
          <form id="form-import-zip">
            <label class="field">
              <span>Zip Archive</span>
              <input type="file" name="file" accept=".zip,application/zip" required>
            </label>
            <label class="field">
              <span>Album Name (optional)</span>
              <input type="text" name="album" placeholder="Defaults to archive filename">
            </label>
            <label class="field">
              <span>Artist (optional)</span>
              <input type="text" name="artist" placeholder="Unknown Artist">
            </label>
            <button type="submit" class="btn">Extract &amp; Group Album</button>
          </form>
        </fieldset>
      </div>

      <fieldset>
        <legend>Import Local Folder (Torrents / Discographies)</legend>
        <form id="form-import-folder">
          <label class="field">
            <span>Folder Path on Disk</span>
            <input type="text" name="path" required placeholder="C:\Users\Razhinka\Downloads\Slipknot">
          </label>
          <div class="grid-2" style="gap:10px;">
            <label class="field">
              <span>Artist Override (optional — reads from tags if empty)</span>
              <input type="text" name="artist" placeholder="Auto from tags">
            </label>
            <label class="field">
              <span>Album Override (optional — reads from tags / folder name)</span>
              <input type="text" name="album" placeholder="Auto from tags / subfolder">
            </label>
          </div>
          <label style="display:flex; align-items:center; gap:6px; margin-bottom:10px;">
            <input type="checkbox" name="move"> Move files instead of copying (leave unchecked to keep torrent seeding)
          </label>
          <button type="submit" class="btn">Scan &amp; Import Folder</button>
        </form>
      </fieldset>
    </section>

    <!-- ALBUMS TAB -->
    <section id="tab-albums" class="tab-view hidden">
      <div class="grid-2">
        <fieldset>
          <legend>Batch Rename Album</legend>
          <form id="form-rename-album">
            <label class="field">
              <span>Existing Album Name</span>
              <input id="rename-old-album" type="text" name="old_album" required placeholder="Old Album">
            </label>
            <label class="field">
              <span>New Album Name</span>
              <input type="text" name="new_album" required placeholder="New Album">
            </label>
            <label class="field">
              <span>Set Artist (optional — leave blank to keep existing)</span>
              <input type="text" name="artist" placeholder="Artist override">
            </label>
            <button type="submit" class="btn">Rename Album Tracks</button>
          </form>
        </fieldset>

        <fieldset>
          <legend>Detected Albums</legend>
          <div id="albums-list" class="muted">Loading albums...</div>
        </fieldset>
      </div>

      <fieldset>
        <legend>Upload Album Cover</legend>
        <form id="form-album-cover">
          <div class="grid-2" style="gap:10px;">
            <label class="field">
              <span>Album Name</span>
              <input id="album-cover-name" type="text" name="album" required placeholder="Album name">
            </label>
            <label class="field">
              <span>Cover Image (JPEG / PNG / WebP / GIF)</span>
              <input id="album-cover-file" type="file" name="file" accept="image/*" required>
            </label>
          </div>
          <button type="submit" class="btn">Apply Cover to Entire Album</button>
        </form>
      </fieldset>

      <fieldset>
        <legend>Strip Artist / Prefix from Track Titles</legend>
        <form id="form-strip-prefix">
          <div class="grid-2" style="gap:10px;">
            <label class="field">
              <span>Album Filter (optional — leave blank for all tracks)</span>
              <input id="strip-prefix-album" type="text" name="album" placeholder="All albums">
            </label>
            <label class="field">
              <span>Custom Prefix (optional — defaults to &quot;&lt;Artist&gt; - &quot;)</span>
              <input type="text" name="prefix" placeholder="e.g. Artist - ">
            </label>
          </div>
          <button type="submit" class="btn">Strip Artist / Prefix from Track Titles</button>
        </form>
      </fieldset>
    </section>

    <!-- PLAYLISTS TAB -->
    <section id="tab-playlists" class="tab-view hidden">
      <div class="grid-2">
        <fieldset>
          <legend>Playlists</legend>
          <div id="playlists-list" class="muted">Loading playlists...</div>
        </fieldset>

        <fieldset>
          <legend>Create / Update Playlist</legend>
          <form id="form-playlist">
            <input type="hidden" name="id" id="pl-id">
            <label class="field">
              <span>Playlist Name</span>
              <input type="text" name="name" id="pl-name" required placeholder="Late Night FLACs">
            </label>
            <label class="field">
              <span>Comment (optional)</span>
              <input type="text" name="comment" id="pl-comment" placeholder="Curated favorites">
            </label>
            <label class="field">
              <span>Tracks</span>
              <div id="pl-tracks-checklist" class="track-checklist"></div>
            </label>
            <div style="display:flex; gap:8px;">
              <button type="submit" class="btn">Save Playlist</button>
              <button type="button" id="pl-reset-btn" class="btn">Clear Form</button>
            </div>
          </form>
        </fieldset>
      </div>
    </section>
  </main>
</div>

<!-- EDIT TRACK MODAL -->
<div id="edit-modal" class="modal-backdrop hidden">
  <div class="modal">
    <div class="modal-header">
      <h3>Edit Track &amp; Media</h3>
      <button type="button" id="modal-close-btn" class="btn btn-sm" title="Close">Close</button>
    </div>
    <div class="modal-body">
      <form id="form-edit-track">
        <input type="hidden" id="edit-id">
        <label class="field"><span>Title</span><input type="text" id="edit-title" required></label>
        <label class="field"><span>Artist</span><input type="text" id="edit-artist" required></label>
        <div class="grid-2" style="gap:10px;">
          <label class="field"><span>Album</span><input type="text" id="edit-album"></label>
          <label class="field"><span>Track #</span><input type="number" id="edit-track-number" min="0"></label>
        </div>
        <label class="field"><span>External Cover URL</span><input type="url" id="edit-cover-url" placeholder="https://..."></label>
        <label style="display:flex; align-items:center; gap:6px; margin-bottom:10px; font-weight:bold;">
          <input type="checkbox" id="edit-starred"> ★ Starred (Pinned &amp; Synced)
        </label>
        <button type="submit" class="btn">Save Metadata</button>
      </form>

      <hr>
      <form id="form-upload-cover">
        <label class="field">
          <span>Upload Cover Image (JPEG / PNG / WebP / GIF)</span>
          <input type="file" id="cover-file-input" accept="image/*" required>
        </label>
        <button type="submit" class="btn">Upload Cover</button>
      </form>

      <hr>
      <form id="form-hotswap-audio">
        <label class="field">
          <span>Hot-Swap Audio File (preserves ID, stars &amp; playlists)</span>
          <input type="file" id="hotswap-file-input" accept=".flac,.mp3,.m4a,.opus,.ogg,.wav" required>
        </label>
        <button type="submit" class="btn">Hot-Swap Audio</button>
      </form>
    </div>
  </div>
</div>

<div id="toast" class="toast hidden"></div>

<script>
(function() {
  let tracksCache = [];
  let knownAlbums = new Set();
  let playlistsCache = [];
  let toastTimer = null;
  let draggedTrackId = null;

  function escapeHtml(s) {
    return String(s || "").replace(/[&<>"']/g, function(ch) {
      return {"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;","'":"&#39;"}[ch];
    });
  }

  function formatBytes(n) {
    if (!n || n <= 0) return "0 B";
    const units = ["B", "KB", "MB", "GB"];
    let i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    return (i === 0 ? n : n.toFixed(1)) + " " + units[i];
  }

  function showToast(msg, kind) {
    const el = document.getElementById("toast");
    el.textContent = msg;
    el.className = "toast " + (kind || "ok");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.add("hidden"), 3500);
  }

  async function api(url, opts) {
    const res = await fetch(url, opts);
    const text = await res.text();
    let data = {};
    try { data = text ? JSON.parse(text) : {}; } catch (_) {}
    if (!res.ok) {
      throw new Error(data.error || ("HTTP " + res.status));
    }
    return data;
  }

  // Tabs
  document.querySelectorAll(".tab-btn").forEach(btn => {
    btn.addEventListener("click", () => {
      document.querySelectorAll(".tab-btn").forEach(b => b.classList.remove("active"));
      btn.classList.add("active");
      const tab = btn.dataset.tab;
      document.querySelectorAll(".tab-view").forEach(v => v.classList.add("hidden"));
      document.getElementById("tab-" + tab).classList.remove("hidden");
      if (tab === "albums") renderAlbums();
      if (tab === "playlists") loadPlaylists();
    });
  });

  async function loadTracks() {
    const q = document.getElementById("search-input").value.trim();
    const albumSel = document.getElementById("album-filter");
    const album = albumSel ? albumSel.value : "";
    const params = new URLSearchParams();
    if (q) params.set("q", q);
    if (album) params.set("album", album);
    const qs = params.toString();
    const url = qs ? ("/api/tracks?" + qs) : "/api/tracks";
    try {
      const data = await api(url);
      tracksCache = data.tracks || [];
      if (!album && !q) {
        knownAlbums = new Set();
      }
      tracksCache.forEach(t => {
        if (t.album) knownAlbums.add(t.album);
      });
      renderAlbumFilter();
      renderTracks();
      renderAlbumTiles();
      renderAlbums();
      renderPlaylistChecklist();
    } catch (err) {
      showToast("Failed to load tracks: " + err.message, "error");
    }
  }

  function renderAlbumFilter() {
    const sel = document.getElementById("album-filter");
    if (!sel) return;
    const current = sel.value;
    const albums = Array.from(knownAlbums).sort((a, b) => a.localeCompare(b));
    sel.innerHTML = '<option value="">All Albums</option>' +
      albums.map(a => '<option value="' + escapeHtml(a) + '">' + escapeHtml(a) + '</option>').join("");
    if (current && albums.includes(current)) {
      sel.value = current;
    }
  }

  function renderTracks() {
    const tbody = document.getElementById("tracks-tbody");
    const totalBytes = tracksCache.reduce((acc, t) => acc + (t.file_size_bytes || 0), 0);
    const starredCount = tracksCache.filter(t => !!t.is_starred).length;
    const cloudCount = tracksCache.filter(t => !!t.gdrive_file_id).length;

    document.getElementById("library-stats").textContent =
      tracksCache.length + " tracks (" + starredCount + " starred, " + cloudCount + " cloud) · " + formatBytes(totalBytes);

    if (tracksCache.length === 0) {
      tbody.innerHTML = '<tr><td colspan="10" class="muted">No tracks found. Import audio in the Import tab.</td></tr>';
      return;
    }

    tbody.innerHTML = tracksCache.map(t => {
      const coverSrc = "/api/tracks/" + encodeURIComponent(t.id) + "/cover?t=" + encodeURIComponent(t.updated_at || "");
      const ext = (t.file_ext || "").toUpperCase();
      const fmtClass = ext === "FLAC" ? "badge badge-flac" : "badge badge-accent";
      const gdriveBadge = t.gdrive_file_id ? '<span class="badge badge-gdrive">GDRIVE</span>' : "";
      return '<tr draggable="true" data-id="' + escapeHtml(t.id) + '">' +
        '<td class="drag-handle" title="Drag to reorder">⋮⋮</td>' +
        '<td><div class="cover-thumb"><img src="' + coverSrc + '" onerror="this.style.display=\'none\'; this.parentNode.textContent=\'♪\';"></div></td>' +
        '<td><button type="button" class="star-btn ' + (t.is_starred ? "starred" : "") + '" data-action="star" title="Toggle Star">' + (t.is_starred ? "★" : "☆") + '</button></td>' +
        '<td><strong>' + escapeHtml(t.title) + '</strong><div class="track-id-sub">' + escapeHtml(t.id) + '</div></td>' +
        '<td>' + escapeHtml(t.artist) + '</td>' +
        '<td>' + escapeHtml(t.album || "—") + '</td>' +
        '<td class="lcd-cell">' + (t.track_number || "—") + '</td>' +
        '<td><span class="' + fmtClass + '">' + escapeHtml(ext) + '</span> <span class="lcd-cell">' + formatBytes(t.file_size_bytes) + '</span></td>' +
        '<td><span class="badge">' + escapeHtml(t.source_type) + '</span>' + gdriveBadge + '</td>' +
        '<td><div class="actions">' +
          '<button type="button" class="btn btn-sm" data-action="move-up" title="Move Up">↑</button>' +
          '<button type="button" class="btn btn-sm" data-action="move-down" title="Move Down">↓</button>' +
          '<button type="button" class="btn btn-sm" data-action="edit">Edit</button>' +
          '<button type="button" class="btn btn-sm" data-action="hotswap">Hot-Swap</button>' +
          '<button type="button" class="btn btn-sm btn-danger" data-action="delete">Delete</button>' +
        '</div></td>' +
      '</tr>';
    }).join("");
  }

  async function saveTrackOrder(movedTrack) {
    const albumSel = document.getElementById("album-filter");
    const filteredAlbum = albumSel ? albumSel.value : "";
    let ids;
    if (filteredAlbum) {
      ids = tracksCache.map(t => t.id);
    } else {
      const targetAlbum = (movedTrack.album || "").toLowerCase();
      ids = tracksCache.filter(t => (t.album || "").toLowerCase() === targetAlbum).map(t => t.id);
    }
    if (!ids.length) return;
    try {
      await api("/api/tracks/reorder", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify({track_ids: ids, start_at: 1})
      });
      showToast("Track order saved", "ok");
      await loadTracks();
    } catch (err) {
      showToast("Failed to save track order: " + err.message, "error");
    }
  }

  function clearDragClasses() {
    document.querySelectorAll("#tracks-tbody tr").forEach(tr => {
      tr.classList.remove("dragging", "drag-over-top", "drag-over-bottom");
    });
  }

  const tracksTbody = document.getElementById("tracks-tbody");
  tracksTbody.addEventListener("dragstart", (e) => {
    const row = e.target.closest("tr[data-id]");
    if (!row) return;
    draggedTrackId = row.dataset.id;
    row.classList.add("dragging");
    if (e.dataTransfer) {
      e.dataTransfer.effectAllowed = "move";
      e.dataTransfer.setData("text/plain", draggedTrackId);
    }
  });

  tracksTbody.addEventListener("dragover", (e) => {
    e.preventDefault();
    if (e.dataTransfer) e.dataTransfer.dropEffect = "move";
    const targetRow = e.target.closest("tr[data-id]");
    document.querySelectorAll("#tracks-tbody tr").forEach(tr => {
      tr.classList.remove("drag-over-top", "drag-over-bottom");
    });
    if (!targetRow || targetRow.dataset.id === draggedTrackId) return;
    const rect = targetRow.getBoundingClientRect();
    const isTopHalf = (e.clientY - rect.top) < (rect.height / 2);
    targetRow.classList.add(isTopHalf ? "drag-over-top" : "drag-over-bottom");
  });

  tracksTbody.addEventListener("dragleave", (e) => {
    const row = e.target.closest("tr[data-id]");
    if (row) row.classList.remove("drag-over-top", "drag-over-bottom");
  });

  tracksTbody.addEventListener("dragend", () => {
    draggedTrackId = null;
    clearDragClasses();
  });

  tracksTbody.addEventListener("drop", async (e) => {
    e.preventDefault();
    const targetRow = e.target.closest("tr[data-id]");
    const sourceId = draggedTrackId || (e.dataTransfer && e.dataTransfer.getData("text/plain"));
    const isTopHalf = targetRow ? targetRow.classList.contains("drag-over-top") : false;
    clearDragClasses();
    draggedTrackId = null;

    if (!sourceId || !targetRow || sourceId === targetRow.dataset.id) return;
    const fromIdx = tracksCache.findIndex(t => t.id === sourceId);
    const toIdx = tracksCache.findIndex(t => t.id === targetRow.dataset.id);
    if (fromIdx < 0 || toIdx < 0) return;

    const [moved] = tracksCache.splice(fromIdx, 1);
    let insertIdx = tracksCache.findIndex(t => t.id === targetRow.dataset.id);
    if (!isTopHalf) insertIdx += 1;
    tracksCache.splice(insertIdx, 0, moved);
    renderTracks();
    await saveTrackOrder(moved);
  });

  document.getElementById("tracks-tbody").addEventListener("click", async (e) => {
    const btn = e.target.closest("button");
    if (!btn) return;
    const row = e.target.closest("tr");
    const id = row && row.dataset.id;
    const idx = tracksCache.findIndex(t => t.id === id);
    const track = idx >= 0 ? tracksCache[idx] : null;
    if (!track) return;

    const action = btn.dataset.action;
    if (action === "move-up" || action === "move-down") {
      const targetIdx = action === "move-up" ? idx - 1 : idx + 1;
      if (targetIdx < 0 || targetIdx >= tracksCache.length) return;
      const [moved] = tracksCache.splice(idx, 1);
      tracksCache.splice(targetIdx, 0, moved);
      renderTracks();
      await saveTrackOrder(moved);
    } else if (action === "star") {
      try {
        await api("/api/tracks/" + encodeURIComponent(id), {
          method: "PATCH",
          headers: {"Content-Type": "application/json"},
          body: JSON.stringify({is_starred: !track.is_starred})
        });
        await loadTracks();
      } catch (err) {
        showToast(err.message, "error");
      }
    } else if (action === "edit" || action === "hotswap") {
      openEditModal(track);
    } else if (action === "delete") {
      if (!confirm('Delete "' + track.title + '" from disk and library?')) return;
      try {
        await api("/api/tracks/" + encodeURIComponent(id), {method: "DELETE"});
        showToast("Track deleted", "ok");
        await loadTracks();
      } catch (err) {
        showToast(err.message, "error");
      }
    }
  });

  function openEditModal(t) {
    document.getElementById("edit-id").value = t.id;
    document.getElementById("edit-title").value = t.title || "";
    document.getElementById("edit-artist").value = t.artist || "";
    document.getElementById("edit-album").value = t.album || "";
    document.getElementById("edit-track-number").value = t.track_number || 0;
    document.getElementById("edit-cover-url").value = t.cover_url || "";
    document.getElementById("edit-starred").checked = !!t.is_starred;
    document.getElementById("cover-file-input").value = "";
    document.getElementById("hotswap-file-input").value = "";
    document.getElementById("edit-modal").classList.remove("hidden");
  }

  document.getElementById("modal-close-btn").addEventListener("click", () => {
    document.getElementById("edit-modal").classList.add("hidden");
  });

  document.getElementById("form-edit-track").addEventListener("submit", async (e) => {
    e.preventDefault();
    const id = document.getElementById("edit-id").value;
    try {
      await api("/api/tracks/" + encodeURIComponent(id), {
        method: "PATCH",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify({
          title: document.getElementById("edit-title").value,
          artist: document.getElementById("edit-artist").value,
          album: document.getElementById("edit-album").value,
          track_number: parseInt(document.getElementById("edit-track-number").value || "0", 10),
          cover_url: document.getElementById("edit-cover-url").value,
          is_starred: document.getElementById("edit-starred").checked
        })
      });
      showToast("Metadata saved", "ok");
      document.getElementById("edit-modal").classList.add("hidden");
      await loadTracks();
    } catch (err) {
      showToast(err.message, "error");
    }
  });

  document.getElementById("form-upload-cover").addEventListener("submit", async (e) => {
    e.preventDefault();
    const id = document.getElementById("edit-id").value;
    const file = document.getElementById("cover-file-input").files[0];
    if (!file) return;
    const fd = new FormData();
    fd.append("file", file);
    try {
      await api("/api/tracks/" + encodeURIComponent(id) + "/cover", {method: "POST", body: fd});
      showToast("Cover uploaded", "ok");
      await loadTracks();
    } catch (err) {
      showToast(err.message, "error");
    }
  });

  document.getElementById("form-hotswap-audio").addEventListener("submit", async (e) => {
    e.preventDefault();
    const id = document.getElementById("edit-id").value;
    const file = document.getElementById("hotswap-file-input").files[0];
    if (!file) return;
    const fd = new FormData();
    fd.append("file", file);
    try {
      await api("/api/tracks/" + encodeURIComponent(id) + "/audio", {method: "POST", body: fd});
      showToast("Audio hot-swapped successfully", "ok");
      document.getElementById("edit-modal").classList.add("hidden");
      await loadTracks();
    } catch (err) {
      showToast(err.message, "error");
    }
  });

  // Imports
  document.getElementById("form-import-url").addEventListener("submit", async (e) => {
    e.preventDefault();
    const fd = new FormData(e.target);
    try {
      await api("/api/import/url", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify({
          url: fd.get("url"),
          title: fd.get("title"),
          artist: fd.get("artist"),
          album: fd.get("album")
        })
      });
      e.target.reset();
      showToast("URL imported", "ok");
      await loadTracks();
    } catch (err) {
      showToast(err.message, "error");
    }
  });

  document.getElementById("form-import-file").addEventListener("submit", async (e) => {
    e.preventDefault();
    const fd = new FormData(e.target);
    try {
      await api("/api/import/file", {method: "POST", body: fd});
      e.target.reset();
      showToast("Track uploaded", "ok");
      await loadTracks();
    } catch (err) {
      showToast(err.message, "error");
    }
  });

  const dropZone = document.getElementById("file-drop-zone");
  dropZone.addEventListener("dragover", (e) => { e.preventDefault(); dropZone.classList.add("dragover"); });
  dropZone.addEventListener("dragleave", () => dropZone.classList.remove("dragover"));
  dropZone.addEventListener("drop", (e) => {
    e.preventDefault();
    dropZone.classList.remove("dragover");
    if (e.dataTransfer && e.dataTransfer.files.length) {
      document.getElementById("single-file-input").files = e.dataTransfer.files;
    }
  });

  document.getElementById("form-import-zip").addEventListener("submit", async (e) => {
    e.preventDefault();
    const fd = new FormData(e.target);
    try {
      const res = await api("/api/import/zip", {method: "POST", body: fd});
      e.target.reset();
      showToast("Imported " + (res.tracks ? res.tracks.length : 0) + " tracks", "ok");
      await loadTracks();
    } catch (err) {
      showToast(err.message, "error");
    }
  });

  document.getElementById("form-import-folder").addEventListener("submit", async (e) => {
    e.preventDefault();
    const form = e.target;
    const pathVal = form.elements["path"].value.trim();
    const artistVal = form.elements["artist"].value.trim();
    const albumVal = form.elements["album"].value.trim();
    const moveVal = !!form.elements["move"].checked;
    try {
      const res = await api("/api/import/folder", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify({
          path: pathVal,
          artist: artistVal,
          album: albumVal,
          move: moveVal
        })
      });
      form.reset();
      showToast("Imported " + (res.imported || 0) + " tracks from folder", "ok");
      await loadTracks();
    } catch (err) {
      showToast(err.message, "error");
    }
  });

  // Albums
  function renderAlbums() {
    const counts = {};
    tracksCache.forEach(t => {
      const name = t.album || "(No Album)";
      counts[name] = (counts[name] || 0) + 1;
    });
    const el = document.getElementById("albums-list");
    const keys = Object.keys(counts).sort();
    if (keys.length === 0) {
      el.innerHTML = '<div class="muted">No albums yet.</div>';
      return;
    }
    el.innerHTML = keys.map(name =>
      '<div class="playlist-card">' +
        '<div><strong>' + escapeHtml(name) + '</strong> <span class="muted">(' + counts[name] + ' tracks)</span></div>' +
        (name !== "(No Album)" ? '<button type="button" class="btn btn-sm" data-album="' + escapeHtml(name) + '">Select</button>' : '') +
      '</div>'
    ).join("");
  }

  document.getElementById("albums-list").addEventListener("click", (e) => {
    const btn = e.target.closest("button[data-album]");
    if (!btn) return;
    document.getElementById("rename-old-album").value = btn.dataset.album;
    const stripAlbum = document.getElementById("strip-prefix-album");
    if (stripAlbum) stripAlbum.value = btn.dataset.album;
    const coverAlbum = document.getElementById("album-cover-name");
    if (coverAlbum) coverAlbum.value = btn.dataset.album;
  });

  document.getElementById("form-strip-prefix").addEventListener("submit", async (e) => {
    e.preventDefault();
    const fd = new FormData(e.target);
    try {
      const res = await api("/api/albums/strip-prefix", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify({
          album: fd.get("album"),
          prefix: fd.get("prefix")
        })
      });
      showToast("Stripped prefix from " + (res.updated || 0) + " tracks", "ok");
      await loadTracks();
    } catch (err) {
      showToast(err.message, "error");
    }
  });

  document.getElementById("form-rename-album").addEventListener("submit", async (e) => {
    e.preventDefault();
    const fd = new FormData(e.target);
    try {
      const res = await api("/api/albums/rename", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify({
          old_album: fd.get("old_album"),
          new_album: fd.get("new_album"),
          artist: fd.get("artist")
        })
      });
      showToast("Updated " + (res.updated || 0) + " tracks", "ok");
      await loadTracks();
    } catch (err) {
      showToast(err.message, "error");
    }
  });

  // Playlists
  async function loadPlaylists() {
    try {
      const data = await api("/api/playlists");
      playlistsCache = data.playlists || [];
      renderPlaylists();
      renderPlaylistChecklist();
    } catch (err) {
      showToast("Failed to load playlists: " + err.message, "error");
    }
  }

  function renderPlaylists() {
    const el = document.getElementById("playlists-list");
    if (playlistsCache.length === 0) {
      el.innerHTML = '<div class="muted">No playlists created yet.</div>';
      return;
    }
    el.innerHTML = playlistsCache.map(pl =>
      '<div class="playlist-card">' +
        '<div><strong>' + escapeHtml(pl.name) + '</strong> ' +
        '<span class="muted">(' + (pl.track_ids ? pl.track_ids.length : 0) + ' tracks)</span>' +
        (pl.comment ? '<div class="muted">' + escapeHtml(pl.comment) + '</div>' : '') +
        '</div>' +
        '<div class="actions">' +
          '<button type="button" class="btn btn-sm" data-pl-edit="' + escapeHtml(pl.id) + '">Edit</button>' +
          '<button type="button" class="btn btn-sm btn-danger" data-pl-del="' + escapeHtml(pl.id) + '">Delete</button>' +
        '</div>' +
      '</div>'
    ).join("");
  }

  function renderPlaylistChecklist(selectedIDs) {
    const sel = new Set(selectedIDs || []);
    const box = document.getElementById("pl-tracks-checklist");
    if (tracksCache.length === 0) {
      box.innerHTML = '<div class="muted">No tracks in library.</div>';
      return;
    }
    box.innerHTML = tracksCache.map(t =>
      '<label class="track-check-item">' +
        '<input type="checkbox" name="pl_track" value="' + escapeHtml(t.id) + '" ' + (sel.has(t.id) ? "checked" : "") + '>' +
        '<span>' + escapeHtml(t.artist) + ' — ' + escapeHtml(t.title) + '</span>' +
      '</label>'
    ).join("");
  }

  document.getElementById("playlists-list").addEventListener("click", async (e) => {
    const editBtn = e.target.closest("button[data-pl-edit]");
    const delBtn = e.target.closest("button[data-pl-del]");
    if (editBtn) {
      const pl = playlistsCache.find(p => p.id === editBtn.dataset.plEdit);
      if (!pl) return;
      document.getElementById("pl-id").value = pl.id;
      document.getElementById("pl-name").value = pl.name;
      document.getElementById("pl-comment").value = pl.comment || "";
      renderPlaylistChecklist(pl.track_ids || []);
    } else if (delBtn) {
      const id = delBtn.dataset.plDel;
      try {
        await api("/api/playlists/" + encodeURIComponent(id), {method: "DELETE"});
        showToast("Playlist deleted", "ok");
        await loadPlaylists();
      } catch (err) {
        showToast(err.message, "error");
      }
    }
  });

  document.getElementById("pl-reset-btn").addEventListener("click", () => {
    document.getElementById("form-playlist").reset();
    document.getElementById("pl-id").value = "";
    renderPlaylistChecklist([]);
  });

  document.getElementById("form-playlist").addEventListener("submit", async (e) => {
    e.preventDefault();
    const trackIDs = Array.from(document.querySelectorAll('#pl-tracks-checklist input[name="pl_track"]:checked'))
      .map(cb => cb.value);
    try {
      await api("/api/playlists", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify({
          id: document.getElementById("pl-id").value,
          name: document.getElementById("pl-name").value,
          comment: document.getElementById("pl-comment").value,
          track_ids: trackIDs
        })
      });
      document.getElementById("form-playlist").reset();
      document.getElementById("pl-id").value = "";
      renderPlaylistChecklist([]);
      showToast("Playlist saved", "ok");
      await loadPlaylists();
    } catch (err) {
      showToast(err.message, "error");
    }
  });

  function setLibraryView(mode) {
    const isAlbums = mode === "albums";
    document.getElementById("view-tracks-btn").classList.toggle("active", !isAlbums);
    document.getElementById("view-albums-btn").classList.toggle("active", isAlbums);
    document.getElementById("tracks-table-wrap").classList.toggle("hidden", isAlbums);
    document.getElementById("albums-grid").classList.toggle("hidden", !isAlbums);
  }

  function renderAlbumTiles() {
    const grid = document.getElementById("albums-grid");
    if (!grid) return;
    if (tracksCache.length === 0) {
      grid.innerHTML = '<div class="muted">No albums found.</div>';
      return;
    }

    const groups = new Map();
    tracksCache.forEach(t => {
      const rawAlbum = (t.album || "").trim();
      const key = rawAlbum || "__NO_ALBUM__";
      if (!groups.has(key)) {
        groups.set(key, {
          key: key,
          name: rawAlbum || "Singles / (No Album)",
          rawAlbum: rawAlbum,
          tracks: [],
          artists: new Set(),
          formats: new Set(),
          totalBytes: 0,
          coverTrack: t
        });
      }
      const g = groups.get(key);
      g.tracks.push(t);
      if (t.artist) g.artists.add(t.artist);
      if (t.file_ext) g.formats.add(t.file_ext.toUpperCase());
      g.totalBytes += (t.file_size_bytes || 0);
    });

    const list = Array.from(groups.values()).sort((a, b) => {
      if (a.key === "__NO_ALBUM__") return 1;
      if (b.key === "__NO_ALBUM__") return -1;
      return a.name.localeCompare(b.name);
    });

    grid.innerHTML = list.map(g => {
      const artistsArr = Array.from(g.artists);
      const artistLabel = artistsArr.length === 1 ? artistsArr[0] : (artistsArr.length > 1 ? "Various Artists" : "Unknown Artist");
      const coverSrc = "/api/tracks/" + encodeURIComponent(g.coverTrack.id) + "/cover?t=" + encodeURIComponent(g.coverTrack.updated_at || "");
      const fmtLabel = Array.from(g.formats).join("/");
      return '<div class="album-tile" data-album-open="' + escapeHtml(g.rawAlbum) + '" title="Open album tracks">' +
        '<div class="album-tile-cover"><img src="' + coverSrc + '" onerror="this.style.display=\'none\'; this.parentNode.textContent=\'♪\';"></div>' +
        '<div class="album-tile-meta">' +
          '<div class="album-tile-title">' + escapeHtml(g.name) + '</div>' +
          '<div class="album-tile-artist">' + escapeHtml(artistLabel) + '</div>' +
          '<div class="album-tile-sub">' + g.tracks.length + ' tracks' + (fmtLabel ? ' · ' + escapeHtml(fmtLabel) : '') + ' · ' + formatBytes(g.totalBytes) + '</div>' +
          (g.rawAlbum ? '<div style="margin-top:6px;"><button type="button" class="btn btn-sm" data-album-cover="' + escapeHtml(g.rawAlbum) + '">Set Cover</button></div>' : '') +
        '</div>' +
      '</div>';
    }).join("");
  }

  let pendingAlbumCoverTarget = "";
  const quickAlbumCoverInput = document.getElementById("quick-album-cover-input");

  async function uploadAlbumCover(albumName, file) {
    const fd = new FormData();
    fd.append("album", albumName);
    fd.append("file", file);
    const res = await api("/api/albums/cover", {method: "POST", body: fd});
    showToast("Cover applied to " + (res.updated || 0) + " tracks", "ok");
    await loadTracks();
  }

  quickAlbumCoverInput.addEventListener("change", async () => {
    const file = quickAlbumCoverInput.files && quickAlbumCoverInput.files[0];
    const albumName = pendingAlbumCoverTarget;
    quickAlbumCoverInput.value = "";
    pendingAlbumCoverTarget = "";
    if (!file || !albumName) return;
    try {
      await uploadAlbumCover(albumName, file);
    } catch (err) {
      showToast(err.message, "error");
    }
  });

  document.getElementById("form-album-cover").addEventListener("submit", async (e) => {
    e.preventDefault();
    const albumName = document.getElementById("album-cover-name").value.trim();
    const file = document.getElementById("album-cover-file").files[0];
    if (!albumName || !file) return;
    try {
      await uploadAlbumCover(albumName, file);
      e.target.reset();
    } catch (err) {
      showToast(err.message, "error");
    }
  });

  document.getElementById("view-tracks-btn").addEventListener("click", () => {
    setLibraryView("tracks");
  });

  document.getElementById("view-albums-btn").addEventListener("click", () => {
    const sel = document.getElementById("album-filter");
    if (sel && sel.value !== "") {
      sel.value = "";
      loadTracks();
    }
    setLibraryView("albums");
  });

  document.getElementById("albums-grid").addEventListener("click", (e) => {
    const coverBtn = e.target.closest("button[data-album-cover]");
    if (coverBtn) {
      e.stopPropagation();
      pendingAlbumCoverTarget = coverBtn.dataset.albumCover || "";
      quickAlbumCoverInput.value = "";
      quickAlbumCoverInput.click();
      return;
    }
    const tile = e.target.closest(".album-tile");
    if (!tile) return;
    const albumName = tile.dataset.albumOpen || "";
    const sel = document.getElementById("album-filter");
    if (sel) sel.value = albumName;
    setLibraryView("tracks");
    loadTracks();
  });

  document.getElementById("search-btn").addEventListener("click", loadTracks);
  document.getElementById("refresh-btn").addEventListener("click", loadTracks);
  document.getElementById("album-filter").addEventListener("change", () => {
    setLibraryView("tracks");
    loadTracks();
  });
  document.getElementById("search-input").addEventListener("keydown", (e) => {
    if (e.key === "Enter") loadTracks();
  });

  loadTracks();
})();
</script>
</body>
</html>
`
