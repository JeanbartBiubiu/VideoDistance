package report

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"

	"github.com/jeanbart/videodistance/internal/diff"
)

type htmlPayload struct {
	Report *diff.Report      `json:"report"`
	Images map[string]string `json:"images"` // key -> data:image/png;base64,...
}

// ExportHTML renders a completely self-contained interactive HTML report with embedded evidence frames,
// dual timeline visualization, wipe slider, side-by-side view, heatmap overlay, and A/B blink mode.
func ExportHTML(rep *diff.Report) ([]byte, error) {
	imgData := make(map[string]string, len(rep.Images))
	for k, raw := range rep.Images {
		imgData[k] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)
	}
	payload := htmlPayload{
		Report: rep,
		Images: imgData,
	}
	jsonBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("序列化报告数据失败: %w", err)
	}
	// Prevent accidental </script> termination inside embedded JSON
	safeJSON := bytes.ReplaceAll(jsonBytes, []byte("</"), []byte(`<\/`))

	title := "VideoDistance 差异对比报告"
	if rep.VideoA != nil && rep.VideoB != nil {
		title = fmt.Sprintf("VideoDistance 报告 · %s vs %s", rep.VideoA.FileName, rep.VideoB.FileName)
	}

	var out bytes.Buffer
	out.WriteString(`<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="UTF-8" />
<meta name="viewport" content="width=device-width, initial-scale=1.0" />
<title>`)
	out.WriteString(html.EscapeString(title))
	out.WriteString(`</title>
<style>
:root{
  --bg:#0d1017;--panel:#151923;--panel2:#1b2130;--border:#262e42;
  --text:#e6ecf5;--muted:#8e9bb3;--accent:#3b82f6;--red:#f43f5e;
  --amber:#f59e0b;--green:#10b981;--blue:#38bdf8;
}
*{box-sizing:border-box;margin:0;padding:0}
body{background:var(--bg);color:var(--text);font-family:-apple-system,BlinkMacSystemFont,"Segoe UI","Microsoft YaHei",sans-serif;line-height:1.5;min-height:100vh}
.wrap{max-width:1360px;margin:0 auto;padding:24px}
header{display:flex;justify-content:space-between;align-items:flex-end;gap:16px;padding-bottom:18px;border-bottom:1px solid var(--border);margin-bottom:20px;flex-wrap:wrap}
h1{font-size:20px;font-weight:700;letter-spacing:.2px}
.sub{color:var(--muted);font-size:13px;margin-top:4px}
.cards{display:grid;grid-template-columns:repeat(auto-fit,minmax(180px,1fr));gap:12px;margin-bottom:20px}
.card{background:var(--panel);border:1px solid var(--border);border-radius:10px;padding:14px 16px}
.card .k{font-size:12px;color:var(--muted)}
.card .v{font-size:22px;font-weight:700;margin-top:4px}
.v.red{color:var(--red)} .v.amber{color:var(--amber)} .v.blue{color:var(--blue)} .v.green{color:var(--green)}
.timeline-box{background:var(--panel);border:1px solid var(--border);border-radius:10px;padding:16px;margin-bottom:20px}
.tl-head{display:flex;justify-content:space-between;align-items:center;margin-bottom:12px;font-size:13px;color:var(--muted)}
.legend{display:flex;gap:14px;flex-wrap:wrap}
.legend span{display:inline-flex;align-items:center;gap:6px}
.dot{width:10px;height:10px;border-radius:3px;display:inline-block}
.tl-row{display:flex;align-items:center;gap:12px;margin-bottom:8px}
.tl-label{width:64px;font-size:12px;color:var(--muted);flex-shrink:0}
.tl-track{position:relative;flex:1;height:24px;background:#0a0d13;border-radius:6px;overflow:hidden;border:1px solid var(--border)}
.tl-seg{position:absolute;top:0;bottom:0;cursor:pointer;transition:opacity .15s}
.tl-seg:hover{opacity:.85}
.seg-matched{background:rgba(16,185,129,.28)}
.seg-deleted{background:rgba(244,63,94,.78)}
.seg-inserted{background:rgba(56,189,248,.78)}
.seg-replaced{background:rgba(168,85,247,.75)}
.tl-marker{position:absolute;top:2px;bottom:2px;min-width:5px;background:var(--amber);border-radius:3px;cursor:pointer;box-shadow:0 0 8px rgba(245,158,11,.6)}
.workspace{display:grid;grid-template-columns:340px 1fr;gap:16px;align-items:start}
@media(max-width:960px){.workspace{grid-template-columns:1fr}}
.sidebar{background:var(--panel);border:1px solid var(--border);border-radius:10px;overflow:hidden}
.filters{display:flex;border-bottom:1px solid var(--border)}
.filters button{flex:1;background:none;border:none;color:var(--muted);padding:10px 6px;font-size:12px;cursor:pointer;border-bottom:2px solid transparent}
.filters button.active{color:var(--text);border-bottom-color:var(--accent);background:rgba(59,130,246,.08)}
.ev-list{max-height:620px;overflow-y:auto}
.ev-item{padding:12px 14px;border-bottom:1px solid var(--border);cursor:pointer;transition:background .12s}
.ev-item:hover{background:var(--panel2)}
.ev-item.active{background:rgba(59,130,246,.14);border-left:3px solid var(--accent)}
.ev-top{display:flex;justify-content:space-between;align-items:center;gap:8px}
.badge{font-size:11px;padding:2px 7px;border-radius:999px;font-weight:600}
.b-deleted{background:rgba(244,63,94,.18);color:#fda4af}
.b-inserted{background:rgba(56,189,248,.18);color:#7dd3fc}
.b-replaced{background:rgba(168,85,247,.18);color:#d8b4fe}
.b-visual_edit{background:rgba(245,158,11,.18);color:#fcd34d}
.ev-title{font-size:13px;font-weight:600;margin-top:6px}
.ev-meta{font-size:12px;color:var(--muted);margin-top:3px}
.inspector{background:var(--panel);border:1px solid var(--border);border-radius:10px;padding:16px}
.insp-head{display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;gap:12px;margin-bottom:14px}
.modes{display:flex;gap:6px;background:#0a0d13;padding:4px;border-radius:8px;border:1px solid var(--border)}
.modes button{background:none;border:none;color:var(--muted);padding:6px 12px;border-radius:6px;font-size:12px;cursor:pointer}
.modes button.active{background:var(--accent);color:#fff}
.stage{background:#090b10;border:1px solid var(--border);border-radius:8px;overflow:hidden;position:relative;min-height:360px;display:flex;align-items:center;justify-content:center}
.wipe-wrap{position:relative;width:100%;user-select:none;overflow:hidden}
.wipe-wrap img{display:block;width:100%;height:auto}
.wipe-over{position:absolute;inset:0;overflow:hidden}
.wipe-line{position:absolute;top:0;bottom:0;width:2px;background:#fff;box-shadow:0 0 10px rgba(0,0,0,.8);pointer-events:none}
.wipe-tag{position:absolute;top:12px;padding:4px 10px;font-size:12px;border-radius:6px;background:rgba(0,0,0,.72);color:#fff;pointer-events:none}
.tag-l{left:12px}.tag-r{right:12px}
.sbs{display:grid;grid-template-columns:repeat(auto-fit,minmax(260px,1fr));gap:10px;padding:10px;width:100%}
.sbs figure{background:#10141d;border:1px solid var(--border);border-radius:6px;overflow:hidden}
.sbs img{width:100%;display:block}
.sbs figcaption{padding:6px 10px;font-size:12px;color:var(--muted)}
.empty{padding:48px;text-align:center;color:var(--muted);font-size:14px}
.hint{margin-top:10px;font-size:12px;color:var(--muted);display:flex;justify-content:space-between;flex-wrap:wrap;gap:8px}
</style>
</head>
<body>
<div class="wrap" id="app"></div>
<script>
const DATA = `)
	out.Write(safeJSON)
	out.WriteString(`;
const rep = DATA.report;
const imgs = DATA.images || {};
let curFilter = 'all';
let curMode = 'wipe';
let selectedId = rep.events && rep.events.length ? rep.events[0].id : null;
let wipePct = 50;
let blinkShowB = false;

function fmtTime(sec){
  sec = Math.max(0, sec || 0);
  const ms = Math.round(sec * 1000);
  const s = Math.floor(ms / 1000) % 60;
  const m = Math.floor(ms / 60000) % 60;
  const h = Math.floor(ms / 3600000);
  const t = Math.floor((ms % 1000) / 100);
  const p = n => String(n).padStart(2, '0');
  return h > 0 ? p(h)+':'+p(m)+':'+p(s)+'.'+t : p(m)+':'+p(s)+'.'+t;
}
function kindLabel(k){
  return {deleted:'片段删减',inserted:'新增片段',replaced:'片段替换',visual_edit:'画面修改'}[k] || k;
}
function filteredEvents(){
  const list = rep.events || [];
  if(curFilter === 'timeline') return list.filter(e => e.kind !== 'visual_edit');
  if(curFilter === 'visual') return list.filter(e => e.kind === 'visual_edit');
  return list;
}
function render(){
  const app = document.getElementById('app');
  const durA = Math.max(0.1, rep.videoA ? rep.videoA.duration : 1);
  const durB = Math.max(0.1, rep.videoB ? rep.videoB.duration : 1);
  const list = filteredEvents();
  let ev = (rep.events || []).find(e => e.id === selectedId) || list[0] || null;
  if(ev) selectedId = ev.id;

  const segsA = (rep.timeline || []).map(s => {
    const l = (s.startA / durA * 100).toFixed(3);
    const w = Math.max(0.4, (s.endA - s.startA) / durA * 100).toFixed(3);
    if (s.kind === 'inserted') return '';
    return '<div class="tl-seg seg-'+s.kind+'" style="left:'+l+'%;width:'+w+'%" title="'+s.kind+' '+fmtTime(s.startA)+'-'+fmtTime(s.endA)+'"></div>';
  }).join('');
  const markersA = (rep.events || []).filter(e => e.kind === 'visual_edit').map(e => {
    const l = (e.startA / durA * 100).toFixed(3);
    const w = Math.max(0.5, (e.endA - e.startA) / durA * 100).toFixed(3);
    return '<div class="tl-marker" data-id="'+e.id+'" style="left:'+l+'%;width:'+w+'%" title="'+e.title+'"></div>';
  }).join('');
  const segsB = (rep.timeline || []).map(s => {
    const l = (s.startB / durB * 100).toFixed(3);
    const w = Math.max(0.4, (s.endB - s.startB) / durB * 100).toFixed(3);
    if (s.kind === 'deleted') return '';
    return '<div class="tl-seg seg-'+s.kind+'" style="left:'+l+'%;width:'+w+'%" title="'+s.kind+' '+fmtTime(s.startB)+'-'+fmtTime(s.endB)+'"></div>';
  }).join('');

  app.innerHTML =
    '<header><div><h1>VideoDistance 视频差异对比报告</h1><div class="sub">原版 A: '+(rep.videoA?.fileName||'-')+' ('+rep.videoA?.width+'×'+rep.videoA?.height+', '+fmtTime(durA)+') &nbsp;|&nbsp; 对比版 B: '+(rep.videoB?.fileName||'-')+' ('+rep.videoB?.width+'×'+rep.videoB?.height+', '+fmtTime(durB)+')</div></div><div class="sub">生成时间: '+rep.createdAt+' · 耗时 '+rep.summary.elapsedSec.toFixed(1)+'s</div></header>' +
    '<div class="cards">' +
      ((rep.summary.notes && rep.summary.notes.length) ? '<div class="card" style="grid-column:1/-1;background:rgba(59,130,246,.08);border-color:rgba(59,130,246,.35);padding:10px 14px;font-size:12px"><strong>自动预处理：</strong> ' + rep.summary.notes.join(' &nbsp;|&nbsp; ') + '</div>' : '') +
      '<div class="card"><div class="k">总差异事件</div><div class="v">'+rep.summary.totalEvents+'</div></div>' +
      '<div class="card"><div class="k">删减片段</div><div class="v red">'+rep.summary.deletedCount+' 处 (-'+rep.summary.deletedTotalSec.toFixed(1)+'s)</div></div>' +
      '<div class="card"><div class="k">新增片段</div><div class="v blue">'+rep.summary.insertedCount+' 处 (+'+rep.summary.insertedTotalSec.toFixed(1)+'s)</div></div>' +
      '<div class="card"><div class="k">画面局部修改</div><div class="v amber">'+rep.summary.visualEditCount+' 处</div></div>' +
      '<div class="card"><div class="k">原版匹配覆盖率</div><div class="v green">'+rep.summary.matchedCoverageA.toFixed(1)+'%</div></div>' +
    '</div>' +
    '<div class="timeline-box"><div class="tl-head"><strong>双时间轴对齐总览</strong><div class="legend"><span><i class="dot" style="background:rgba(16,185,129,.55)"></i>匹配区间</span><span><i class="dot" style="background:var(--red)"></i>删减</span><span><i class="dot" style="background:var(--blue)"></i>新增</span><span><i class="dot" style="background:var(--amber)"></i>画面局部修改</span></div></div>' +
      '<div class="tl-row"><div class="tl-label">原版 A</div><div class="tl-track">'+segsA+markersA+'</div></div>' +
      '<div class="tl-row"><div class="tl-label">对比版 B</div><div class="tl-track">'+segsB+'</div></div>' +
    '</div>' +
    '<div class="workspace">' +
      '<div class="sidebar">' +
        '<div class="filters">' +
          '<button class="'+(curFilter==='all'?'active':'')+'" data-f="all">全部 ('+(rep.events||[]).length+')</button>' +
          '<button class="'+(curFilter==='timeline'?'active':'')+'" data-f="timeline">时间轴 ('+(rep.events||[]).filter(e=>e.kind!=='visual_edit').length+')</button>' +
          '<button class="'+(curFilter==='visual'?'active':'')+'" data-f="visual">画面修改 ('+rep.summary.visualEditCount+')</button>' +
        '</div>' +
        '<div class="ev-list">' + (list.length ? list.map(e =>
          '<div class="ev-item '+(ev && e.id===ev.id?'active':'')+'" data-id="'+e.id+'">' +
            '<div class="ev-top"><span class="badge b-'+e.kind+'">'+kindLabel(e.kind)+'</span><span class="ev-meta">'+fmtTime(e.startA)+'</span></div>' +
            '<div class="ev-title">'+e.title+'</div>' +
            '<div class="ev-meta">'+e.description+'</div>' +
          '</div>').join('') : '<div class="empty">当前筛选条件下无差异事件</div>') +
        '</div>' +
      '</div>' +
      '<div class="inspector">' + renderInspector(ev) + '</div>' +
    '</div>';

  bindEvents(ev);
}

function renderInspector(ev){
  if(!ev) return '<div class="empty">两部视频未检测到明显差异 🎉</div>';
  const imgA = imgs[ev.imageAKey] || '';
  const imgB = imgs[ev.imageBKey] || '';
  const imgH = imgs[ev.heatmapKey] || '';
  let body = '';
  if(curMode === 'wipe'){
    body = '<div class="wipe-wrap" id="wipeWrap">' +
      '<img src="'+(imgB || imgA)+'" draggable="false" />' +
      '<div class="wipe-over" id="wipeOver" style="clip-path:inset(0 '+(100-wipePct)+'% 0 0)"><img src="'+(imgA || imgB)+'" draggable="false" /></div>' +
      '<div class="wipe-line" id="wipeLine" style="left:'+wipePct+'%"></div>' +
      '<div class="wipe-tag tag-l">原版 A · '+fmtTime(ev.peakTimeA)+'</div>' +
      '<div class="wipe-tag tag-r">对比版 B · '+fmtTime(ev.peakTimeB)+'</div>' +
    '</div>';
  } else if(curMode === 'heat'){
    body = '<div class="wipe-wrap"><img src="'+(imgH || imgA)+'" /><div class="wipe-tag tag-l">局部 SSIM + 色度差异热力图 & 红框定位</div></div>';
  } else if(curMode === 'sbs'){
    body = '<div class="sbs">' +
      '<figure><img src="'+imgA+'" /><figcaption>原版 A · '+fmtTime(ev.peakTimeA)+'</figcaption></figure>' +
      '<figure><img src="'+imgB+'" /><figcaption>对比版 B · '+fmtTime(ev.peakTimeB)+'</figcaption></figure>' +
      (imgH ? '<figure><img src="'+imgH+'" /><figcaption>红框热力图 · 变更面积 '+ev.changedPct.toFixed(2)+'%</figcaption></figure>' : '') +
    '</div>';
  } else {
    body = '<div class="wipe-wrap" id="blinkBox" style="cursor:pointer"><img src="'+(blinkShowB ? imgB : imgA)+'" /><div class="wipe-tag tag-l">'+(blinkShowB ? '当前显示: 对比版 B' : '当前显示: 原版 A')+'（点击画面或按空格快速闪烁切换）</div></div>';
  }
  return '<div class="insp-head"><div><strong>'+ev.title+'</strong><div class="sub">'+ev.description+'</div></div>' +
    '<div class="modes">' +
      '<button class="'+(curMode==='wipe'?'active':'')+'" data-m="wipe">卷帘对比</button>' +
      (imgH ? '<button class="'+(curMode==='heat'?'active':'')+'" data-m="heat">热力图红框</button>' : '') +
      '<button class="'+(curMode==='sbs'?'active':'')+'" data-m="sbs">并排对比</button>' +
      '<button class="'+(curMode==='blink'?'active':'')+'" data-m="blink">闪烁对比</button>' +
    '</div></div>' +
    '<div class="stage">'+body+'</div>' +
    '<div class="hint"><span>原版区间: '+fmtTime(ev.startA)+' – '+fmtTime(ev.endA)+' &nbsp;|&nbsp; 对比版区间: '+fmtTime(ev.startB)+' – '+fmtTime(ev.endB)+'</span><span>提示: 卷帘模式拖动鼠标对比；闪烁模式按 Space 键秒辨细微 P 图</span></div>';
}

function bindEvents(ev){
  document.querySelectorAll('.filters button').forEach(b => b.onclick = () => { curFilter = b.dataset.f; render(); });
  document.querySelectorAll('.ev-item, .tl-marker').forEach(el => el.onclick = () => {
    selectedId = el.dataset.id;
    const target = (rep.events||[]).find(x => x.id === selectedId);
    if(target && curMode === 'heat' && !target.heatmapKey) curMode = 'wipe';
    render();
  });
  document.querySelectorAll('.modes button').forEach(b => b.onclick = () => { curMode = b.dataset.m; render(); });
  const wipeWrap = document.getElementById('wipeWrap');
  if(wipeWrap){
    const update = e => {
      const r = wipeWrap.getBoundingClientRect();
      wipePct = Math.max(0, Math.min(100, (e.clientX - r.left) / r.width * 100));
      const over = document.getElementById('wipeOver');
      const line = document.getElementById('wipeLine');
      if(over) over.style.clipPath = 'inset(0 '+(100-wipePct)+'% 0 0)';
      if(line) line.style.left = wipePct+'%';
    };
    let down = false;
    wipeWrap.onpointerdown = e => { down = true; update(e); };
    window.onpointerup = () => { down = false; };
    wipeWrap.onpointermove = e => { if(down || e.buttons === 1) update(e); };
  }
  const blinkBox = document.getElementById('blinkBox');
  if(blinkBox){ blinkBox.onclick = () => { blinkShowB = !blinkShowB; render(); }; }
}
window.addEventListener('keydown', e => {
  if(e.code === 'Space' && curMode === 'blink'){ e.preventDefault(); blinkShowB = !blinkShowB; render(); }
});
render();
</script>
</body>
</html>`)

	return out.Bytes(), nil
}
