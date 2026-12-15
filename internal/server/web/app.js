const state = {
  ffmpegOk: false,
  ffmpegPath: '',
  sensitivity: 'medium',
  report: null,
  running: false,
  filter: 'all',
  selectedId: null,
  mode: 'wipe',
  wipePct: 50,
  blinkShowB: false,
  sse: null,
};

const $ = id => document.getElementById(id);

function showToast(msg, type = 'ok', ms = 3600) {
  const el = $('toast');
  el.textContent = msg;
  el.className = 'toast ' + type;
  clearTimeout(el._timer);
  el._timer = setTimeout(() => el.classList.add('hidden'), ms);
}

function fmtTime(sec) {
  sec = Math.max(0, sec || 0);
  const ms = Math.round(sec * 1000);
  const s = Math.floor(ms / 1000) % 60;
  const m = Math.floor(ms / 60000) % 60;
  const h = Math.floor(ms / 3600000);
  const t = Math.floor((ms % 1000) / 100);
  const p = n => String(n).padStart(2, '0');
  return h > 0 ? `${p(h)}:${p(m)}:${p(s)}.${t}` : `${p(m)}:${p(s)}.${t}`;
}

function fmtSize(bytes) {
  if (!bytes) return '';
  if (bytes > 1024 * 1024 * 1024) return (bytes / (1024 ** 3)).toFixed(2) + ' GB';
  return (bytes / (1024 ** 2)).toFixed(1) + ' MB';
}

function kindLabel(k) {
  return { deleted: '片段删减', inserted: '新增片段', replaced: '片段替换', visual_edit: '画面修改' }[k] || k;
}

async function api(url, opts = {}) {
  const res = await fetch(url, opts);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `请求失败 (${res.status})`);
  return data;
}

// 1. Check FFmpeg status
async function checkEnv() {
  try {
    const d = await api('/api/env');
    const pill = $('btnFfmpegStatus');
    state.ffmpegOk = !!d.ok;
    state.ffmpegPath = d.ffmpeg || '';
    if (d.ok) {
      pill.className = 'status-pill ok';
      $('ffmpegStatusText').textContent = 'FFmpeg 就绪';
      pill.title = `FFmpeg: ${d.ffmpeg}\n点击可更换路径`;
    } else {
      pill.className = 'status-pill err';
      $('ffmpegStatusText').textContent = '未检测到 FFmpeg（点击配置）';
      pill.title = d.error || '点击选择 ffmpeg.exe';
    }
  } catch (e) {
    showToast('环境检测失败: ' + e.message, 'err');
  }
}

async function pickFFmpeg() {
  try {
    const picked = await api('/api/pick-file', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ kind: 'ffmpeg' }),
    });
    if (!picked.path) return;
    await api('/api/set-ffmpeg', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path: picked.path }),
    });
    await checkEnv();
    showToast('已成功配置 FFmpeg: ' + picked.path, 'ok');
  } catch (e) {
    showToast(e.message, 'err');
  }
}

// 2. Pick & probe video
async function pickVideo(slot) {
  try {
    const picked = await api('/api/pick-file', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ kind: 'video' }),
    });
    if (!picked.path) return;
    $(slot === 'A' ? 'inputVideoA' : 'inputVideoB').value = picked.path;
    await probeVideo(slot, picked.path);
  } catch (e) {
    showToast(e.message, 'err');
  }
}

async function probeVideo(slot, path) {
  const metaEl = $(slot === 'A' ? 'metaA' : 'metaB');
  if (!path || !path.trim()) {
    metaEl.className = 'meta-chips empty';
    metaEl.textContent = '尚未加载视频';
    return;
  }
  metaEl.className = 'meta-chips empty';
  metaEl.textContent = '正在解析视频元信息...';
  try {
    const info = await api('/api/probe', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path: path.trim() }),
    });
    metaEl.className = 'meta-chips';
    metaEl.innerHTML = [
      `${info.width}×${info.height}`,
      `${info.fps.toFixed(2)} fps`,
      `时长 ${fmtTime(info.duration)}`,
      `${info.codec || 'unknown'}`,
      info.isHDR ? `HDR (${info.colorTransfer})` : 'SDR',
      fmtSize(info.fileSize),
    ].filter(Boolean).map(t => `<span class="chip">${t}</span>`).join('');

    if (slot === 'A') {
      loadPreview(path.trim());
    }
  } catch (e) {
    metaEl.className = 'meta-chips empty';
    metaEl.textContent = '解析失败: ' + e.message;
  }
}

function loadPreview(path) {
  const img = $('previewImg');
  const empty = $('previewEmpty');
  img.onload = () => {
    empty.classList.add('hidden');
    img.classList.remove('hidden');
    updateCropMasks();
  };
  img.onerror = () => {
    empty.classList.remove('hidden');
    img.classList.add('hidden');
  };
  img.src = `/api/preview?path=${encodeURIComponent(path)}&t=${Date.now()}`;
}

function updateCropMasks() {
  const top = Number($('rangeCropTop').value);
  const bot = Number($('rangeCropBottom').value);
  $('valCropTop').textContent = top + '%';
  $('valCropBottom').textContent = bot + '%';

  const imgVisible = !$('previewImg').classList.contains('hidden');
  const mt = $('maskTop');
  const mb = $('maskBottom');
  if (imgVisible && top > 0) {
    mt.style.height = top + '%';
    mt.classList.remove('hidden');
  } else {
    mt.classList.add('hidden');
  }
  if (imgVisible && bot > 0) {
    mb.style.height = bot + '%';
    mb.classList.remove('hidden');
  } else {
    mb.classList.add('hidden');
  }
}

// 3. SSE & Compare Lifecycle
function connectSSE() {
  if (state.sse) state.sse.close();
  const es = new EventSource('/api/events/stream');
  es.addEventListener('progress', e => {
    const p = JSON.parse(e.data);
    renderProgress(p);
  });
  es.addEventListener('done', e => {
    const rep = JSON.parse(e.data);
    state.running = false;
    state.report = rep;
    setRunningUI(false);
    $('btnViewLast').classList.remove('hidden');
    showResultView(rep);
    showToast(`对比完成！共发现 ${rep.summary.totalEvents} 处差异`, 'ok');
  });
  es.addEventListener('error', e => {
    if (!e.data) return;
    const p = JSON.parse(e.data);
    state.running = false;
    setRunningUI(false);
    renderProgress(p);
    showToast(p.message || '分析异常终止', 'err', 5000);
  });
  state.sse = es;
}

function renderProgress(p) {
  $('progressPanel').classList.remove('hidden');
  $('progMessage').textContent = p.message || '';
  $('progPct').textContent = Math.round(p.percent || 0) + '%';
  $('progBar').style.width = Math.min(100, Math.max(0, p.percent || 0)) + '%';
  const stageMap = {
    probing: '解析视频信息', coarse: '1/3 指纹提取', align: '1/3 时间轴对齐',
    fine: '2/3 局部 SSIM 精检', evidence: '3/3 生成差异证据', done: '已完成', error: '出错', canceled: '已取消',
  };
  $('progStage').textContent = '阶段: ' + (stageMap[p.stage] || p.stage);
  $('progCounters').textContent = `时间轴变动: ${p.timelineCuts || 0} · 画面局部修改: ${p.visualEdits || 0}`;
  $('progElapsed').textContent = `耗时: ${(p.elapsedSec || 0).toFixed(1)}s`;
}

function setRunningUI(running) {
  state.running = running;
  $('btnStart').disabled = running;
  $('btnCancel').classList.toggle('hidden', !running);
  if (running) $('progressPanel').classList.remove('hidden');
}

async function startCompare() {
  const a = $('inputVideoA').value.trim();
  const b = $('inputVideoB').value.trim();
  if (!a || !b) {
    showToast('请先选择「原版视频 A」和「对比版视频 B」', 'err');
    return;
  }
  if (!state.ffmpegOk) {
    showToast('尚未检测到 FFmpeg，请先点击右上角配置 ffmpeg.exe 路径', 'err');
    return;
  }
  setRunningUI(true);
  renderProgress({ stage: 'probing', message: '正在启动流式对比引擎...', percent: 2 });
  try {
    await api('/api/compare', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        videoAPath: a,
        videoBPath: b,
        cropTopPct: Number($('rangeCropTop').value),
        cropBottomPct: Number($('rangeCropBottom').value),
        sensitivity: state.sensitivity,
        coarseFPS: 2.0,
        fineFPS: Number($('selectFineFps').value),
        analysisWidth: Number($('selectWidth').value),
        evidenceWidth: 960,
      }),
    });
  } catch (e) {
    setRunningUI(false);
    showToast(e.message, 'err');
  }
}

async function cancelCompare() {
  try {
    await api('/api/cancel', { method: 'POST' });
  } catch (e) {
    showToast(e.message, 'err');
  }
}

// 4. Result Workspace
function showSetupView() {
  $('setupView').classList.remove('hidden');
  $('resultView').classList.add('hidden');
  $('btnSwitchSetup').classList.add('hidden');
  $('btnExportHtml').classList.toggle('hidden', !state.report);
}

function showResultView(rep) {
  state.report = rep;
  state.filter = 'all';
  state.selectedId = rep.events && rep.events.length ? rep.events[0].id : null;
  state.mode = 'wipe';
  $('setupView').classList.add('hidden');
  $('resultView').classList.remove('hidden');
  $('btnSwitchSetup').classList.remove('hidden');
  $('btnExportHtml').classList.remove('hidden');

  renderKPIs(rep);
  renderTimeline(rep);
  renderEventList();
  renderInspector();
}

function renderKPIs(rep) {
  const s = rep.summary;
  const notesHtml = (s.notes && s.notes.length)
    ? `<div class="kpi" style="grid-column:1/-1;padding:10px 14px;background:rgba(59,130,246,.08);border-color:rgba(59,130,246,.35);display:flex;gap:10px;flex-wrap:wrap;align-items:center"><span class="badge badge-inserted">自动预处理</span>${s.notes.map(n => `<span style="font-size:12px;color:var(--text)">${n}</span>`).join('<span class="muted">·</span>')}</div>`
    : '';
  $('kpiGrid').innerHTML = `
    ${notesHtml}
    <div class="kpi"><div class="k">总差异事件</div><div class="v">${s.totalEvents}</div></div>
    <div class="kpi"><div class="k">片段删减</div><div class="v v-red">${s.deletedCount} 处 (-${s.deletedTotalSec.toFixed(1)}s)</div></div>
    <div class="kpi"><div class="k">新增片段</div><div class="v v-blue">${s.insertedCount} 处 (+${s.insertedTotalSec.toFixed(1)}s)</div></div>
    <div class="kpi"><div class="k">画面局部修改</div><div class="v v-amber">${s.visualEditCount} 处</div></div>
    <div class="kpi"><div class="k">原版匹配覆盖率</div><div class="v v-green">${s.matchedCoverageA.toFixed(1)}%</div></div>
    <div class="kpi"><div class="k">总耗时</div><div class="v">${s.elapsedSec.toFixed(1)}s</div></div>
  `;
}

function renderTimeline(rep) {
  const durA = Math.max(0.1, rep.videoA?.duration || 1);
  const durB = Math.max(0.1, rep.videoB?.duration || 1);

  const segsA = (rep.timeline || []).map(seg => {
    if (seg.kind === 'inserted') return '';
    const left = (seg.startA / durA * 100).toFixed(3);
    const width = Math.max(0.5, (seg.endA - seg.startA) / durA * 100).toFixed(3);
    const matchEv = (rep.events || []).find(e => e.kind === seg.kind && Math.abs(e.startA - seg.startA) < 0.25);
    const dataId = matchEv ? `data-id="${matchEv.id}"` : '';
    return `<div class="tl-seg ${seg.kind}" ${dataId} style="left:${left}%;width:${width}%" title="${kindLabel(seg.kind)} ${fmtTime(seg.startA)}–${fmtTime(seg.endA)}"></div>`;
  }).join('');

  const markersA = (rep.events || []).filter(e => e.kind === 'visual_edit').map(ev => {
    const left = (ev.startA / durA * 100).toFixed(3);
    const width = Math.max(0.6, (ev.endA - ev.startA) / durA * 100).toFixed(3);
    const active = ev.id === state.selectedId ? 'active' : '';
    return `<div class="tl-marker ${active}" data-id="${ev.id}" style="left:${left}%;width:${width}%" title="${ev.title} (${fmtTime(ev.startA)})"></div>`;
  }).join('');

  const segsB = (rep.timeline || []).map(seg => {
    if (seg.kind === 'deleted') return '';
    const left = (seg.startB / durB * 100).toFixed(3);
    const width = Math.max(0.5, (seg.endB - seg.startB) / durB * 100).toFixed(3);
    const matchEv = (rep.events || []).find(e => e.kind === seg.kind && Math.abs(e.startB - seg.startB) < 0.25);
    const dataId = matchEv ? `data-id="${matchEv.id}"` : '';
    return `<div class="tl-seg ${seg.kind}" ${dataId} style="left:${left}%;width:${width}%" title="${kindLabel(seg.kind)} ${fmtTime(seg.startB)}–${fmtTime(seg.endB)}"></div>`;
  }).join('');

  $('trackA').innerHTML = segsA + markersA;
  $('trackB').innerHTML = segsB;

  document.querySelectorAll('#trackA [data-id], #trackB [data-id]').forEach(el => {
    el.onclick = () => selectEvent(el.dataset.id);
  });
}

function getFilteredEvents() {
  const all = state.report?.events || [];
  if (state.filter === 'timeline') return all.filter(e => e.kind !== 'visual_edit');
  if (state.filter === 'visual') return all.filter(e => e.kind === 'visual_edit');
  return all;
}

function renderEventList() {
  const all = state.report?.events || [];
  const tlCount = all.filter(e => e.kind !== 'visual_edit').length;
  const visCount = all.filter(e => e.kind === 'visual_edit').length;

  const tabs = $('filterTabs').querySelectorAll('button');
  tabs[0].textContent = `全部 (${all.length})`;
  tabs[1].textContent = `删减/新增 (${tlCount})`;
  tabs[2].textContent = `画面修改 (${visCount})`;
  tabs.forEach(b => b.classList.toggle('active', b.dataset.filter === state.filter));

  const list = getFilteredEvents();
  const container = $('eventList');
  if (!list.length) {
    container.innerHTML = `<div class="empty-state">当前分类下无差异事件</div>`;
    return;
  }

  container.innerHTML = list.map(ev => `
    <div class="ev-item ${ev.id === state.selectedId ? 'active' : ''}" data-id="${ev.id}">
      <div class="ev-top">
        <span class="badge badge-${ev.kind}">${kindLabel(ev.kind)}</span>
        <span class="muted">${fmtTime(ev.startA)}</span>
      </div>
      <div class="ev-title">${ev.title}</div>
      <div class="ev-desc">${ev.description}</div>
    </div>
  `).join('');

  container.querySelectorAll('.ev-item').forEach(el => {
    el.onclick = () => selectEvent(el.dataset.id);
  });
}

function selectEvent(id) {
  state.selectedId = id;
  const ev = (state.report?.events || []).find(e => e.id === id);
  if (ev && state.mode === 'heat' && !ev.heatmapKey) {
    state.mode = 'wipe';
  }
  renderTimeline(state.report);
  renderEventList();
  renderInspector();
}

function renderInspector() {
  const ev = (state.report?.events || []).find(e => e.id === state.selectedId);
  const stage = $('inspectorStage');
  const meta = $('inspectorMeta');

  if (!ev) {
    $('inspTitle').textContent = '两部视频高度一致';
    $('inspDesc').textContent = '未检测到明显删减或画面局部修改（可尝试调高灵敏度或降低忽略区重试）';
    stage.innerHTML = `<div class="empty-state">🎉 未发现差异事件</div>`;
    meta.innerHTML = '';
    return;
  }

  $('inspTitle').textContent = ev.title;
  $('inspDesc').textContent = ev.description;
  $('btnModeHeat').classList.toggle('hidden', !ev.heatmapKey);

  $('modeSwitcher').querySelectorAll('button').forEach(b => {
    b.classList.toggle('active', b.dataset.mode === state.mode);
  });

  const urlA = ev.imageAKey ? `/api/images/${encodeURIComponent(ev.imageAKey)}` : '';
  const urlB = ev.imageBKey ? `/api/images/${encodeURIComponent(ev.imageBKey)}` : '';
  const urlH = ev.heatmapKey ? `/api/images/${encodeURIComponent(ev.heatmapKey)}` : '';

  if (state.mode === 'wipe') {
    stage.innerHTML = `
      <div class="wipe-wrap" id="wipeWrap">
        <img src="${urlB || urlA}" draggable="false" />
        <div class="wipe-over" id="wipeOver" style="clip-path:inset(0 ${100 - state.wipePct}% 0 0)">
          <img src="${urlA || urlB}" draggable="false" />
        </div>
        <div class="wipe-line" id="wipeLine" style="left:${state.wipePct}%"></div>
        <div class="wipe-handle" id="wipeHandle" style="left:${state.wipePct}%">↔</div>
        <div class="img-tag tag-left">原版 A · ${fmtTime(ev.peakTimeA)}</div>
        <div class="img-tag tag-right">对比版 B · ${fmtTime(ev.peakTimeB)}</div>
      </div>`;
    bindWipe();
  } else if (state.mode === 'heat') {
    stage.innerHTML = `
      <div class="wipe-wrap" style="cursor:default">
        <img src="${urlH || urlA}" draggable="false" />
        <div class="img-tag tag-left">局部 SSIM + 色度差异热力图 & 红框标注 (${(ev.boxes || []).length} 处区域)</div>
      </div>`;
  } else if (state.mode === 'sbs') {
    stage.innerHTML = `
      <div class="sbs-grid">
        <figure><img src="${urlA}" /><figcaption>原版 A · ${fmtTime(ev.peakTimeA)}</figcaption></figure>
        <figure><img src="${urlB}" /><figcaption>对比版 B · ${fmtTime(ev.peakTimeB)}</figcaption></figure>
        ${urlH ? `<figure><img src="${urlH}" /><figcaption>红框热力图 · 变更面积 ${ev.changedPct.toFixed(2)}%</figcaption></figure>` : ''}
      </div>`;
  } else {
    stage.innerHTML = `
      <div class="wipe-wrap" id="blinkStage" style="cursor:pointer">
        <img src="${state.blinkShowB ? urlB : urlA}" draggable="false" />
        <div class="img-tag tag-left">${state.blinkShowB ? '对比版 B' : '原版 A'} · 点击画面或按「空格」极速闪烁切换</div>
      </div>`;
    $('blinkStage').onclick = () => {
      state.blinkShowB = !state.blinkShowB;
      renderInspector();
    };
  }

  const extra = ev.kind === 'visual_edit'
    ? `峰值异常度 ${(ev.peakScore * 100).toFixed(0)}% · 变更面积 ${ev.changedPct.toFixed(2)}% · 平均 SSIM ${ev.meanSSIM.toFixed(4)}`
    : `持续时长 ${ev.durationSec.toFixed(2)}s`;

  meta.innerHTML = `
    <span>原版区间: <strong>${fmtTime(ev.startA)} – ${fmtTime(ev.endA)}</strong> &nbsp;|&nbsp; 对比版区间: <strong>${fmtTime(ev.startB)} – ${fmtTime(ev.endB)}</strong></span>
    <span>${extra}</span>
  `;
}

function bindWipe() {
  const wrap = $('wipeWrap');
  if (!wrap) return;
  let dragging = false;
  const move = e => {
    const rect = wrap.getBoundingClientRect();
    state.wipePct = Math.max(0, Math.min(100, ((e.clientX - rect.left) / rect.width) * 100));
    $('wipeOver').style.clipPath = `inset(0 ${100 - state.wipePct}% 0 0)`;
    $('wipeLine').style.left = state.wipePct + '%';
    $('wipeHandle').style.left = state.wipePct + '%';
  };
  wrap.onpointerdown = e => { dragging = true; wrap.setPointerCapture(e.pointerId); move(e); };
  wrap.onpointermove = e => { if (dragging) move(e); };
  wrap.onpointerup = () => { dragging = false; };
}

async function exportHtmlReport() {
  try {
    const res = await api('/api/export-html', { method: 'POST' });
    if (res.canceled) return;
    showToast('离线交互式 HTML 报告已保存至: ' + res.savedPath, 'ok', 5000);
  } catch (e) {
    showToast('导出失败: ' + e.message, 'err');
  }
}

// Wire DOM events
function init() {
  $('btnFfmpegStatus').onclick = pickFFmpeg;
  $('btnPickA').onclick = () => pickVideo('A');
  $('btnPickB').onclick = () => pickVideo('B');
  $('inputVideoA').onchange = e => probeVideo('A', e.target.value);
  $('inputVideoB').onchange = e => probeVideo('B', e.target.value);

  $('sensitivityControl').querySelectorAll('button').forEach(btn => {
    btn.onclick = () => {
      state.sensitivity = btn.dataset.val;
      $('sensitivityControl').querySelectorAll('button').forEach(b => b.classList.toggle('active', b === btn));
    };
  });

  $('rangeCropTop').oninput = updateCropMasks;
  $('rangeCropBottom').oninput = updateCropMasks;
  $('btnStart').onclick = startCompare;
  $('btnCancel').onclick = cancelCompare;
  $('btnSwitchSetup').onclick = showSetupView;
  $('btnViewLast').onclick = () => { if (state.report) showResultView(state.report); };
  $('btnExportHtml').onclick = exportHtmlReport;

  $('filterTabs').querySelectorAll('button').forEach(btn => {
    btn.onclick = () => {
      state.filter = btn.dataset.filter;
      const list = getFilteredEvents();
      if (list.length && !list.some(e => e.id === state.selectedId)) {
        state.selectedId = list[0].id;
      }
      renderEventList();
      renderInspector();
    };
  });

  $('modeSwitcher').querySelectorAll('button').forEach(btn => {
    btn.onclick = () => {
      state.mode = btn.dataset.mode;
      renderInspector();
    };
  });

  window.addEventListener('keydown', e => {
    if ($('resultView').classList.contains('hidden')) return;
    if (e.target.tagName === 'INPUT' || e.target.tagName === 'SELECT') return;

    if (e.code === 'Space' && state.mode === 'blink') {
      e.preventDefault();
      state.blinkShowB = !state.blinkShowB;
      renderInspector();
    } else if (e.key === '1') { state.mode = 'wipe'; renderInspector(); }
    else if (e.key === '2' && !$('btnModeHeat').classList.contains('hidden')) { state.mode = 'heat'; renderInspector(); }
    else if (e.key === '3') { state.mode = 'sbs'; renderInspector(); }
    else if (e.key === '4') { state.mode = 'blink'; renderInspector(); }
    else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      const list = getFilteredEvents();
      const idx = list.findIndex(x => x.id === state.selectedId);
      if (idx >= 0) {
        e.preventDefault();
        const next = e.key === 'ArrowDown' ? Math.min(list.length - 1, idx + 1) : Math.max(0, idx - 1);
        selectEvent(list[next].id);
      }
    }
  });

  checkEnv();
  connectSSE();
}

init();
