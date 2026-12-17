'use strict';
// Giao diện điện thoại của LayMaVach. Phần đọc tờ khai, tra taichinhcong và vẽ PDF chạy bằng Go (mv.wasm) ngay trong máy.
const $ = (s, el = document) => el.querySelector(s);
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const PROXY = new URL('tcc/', location.href).href;
const WORKERS = 3;
const RECHECK_MIN = 30;
const LABEL = { OK: 'Có mã vạch', CHUA_TKTQ: 'Chưa thông quan', DA_QUA: 'Đã qua KVGS', LOI: 'Lỗi', LOI_TRANG: 'Lỗi trang', CHO: 'Đang chờ', DANG: 'Đang tra…' };

// ---------- Lưu trong máy (IndexedDB) ----------
let dbp;
function db() {
  if (!dbp) dbp = new Promise((res, rej) => {
    const r = indexedDB.open('laymavach', 1);
    r.onupgradeneeded = () => r.result.createObjectStore('lo', { keyPath: 'key' });
    r.onsuccess = () => res(r.result);
    r.onerror = () => rej(r.error);
  });
  return dbp;
}
async function store(mode, fn) {
  const d = await db();
  return new Promise((res, rej) => {
    const t = d.transaction('lo', mode);
    const out = fn(t.objectStore('lo'));
    t.oncomplete = () => res(out && out.result);
    t.onerror = () => rej(t.error);
  });
}
const dbAll = () => store('readonly', (s) => s.getAll());
const dbPut = (rec) => store('readwrite', (s) => s.put(rec)).catch((e) => toast('Không lưu được vào máy: ' + e.message));
const dbDel = (key) => store('readwrite', (s) => s.delete(key));

// ---------- Trạng thái ----------
let los = []; // {key, job, pdf(Blob), page, added, file}
let filter = 'all';
let query = '';
const queue = [];
let running = 0, batchTotal = 0, batchDone = 0;
let ready = false;
let pendingFiles = null;

// ---------- Tải bộ xử lý Go ----------
async function boot() {
  try {
    los = (await dbAll()) || [];
  } catch (e) { los = []; banner('Trình duyệt không cho lưu dữ liệu (chế độ ẩn danh?). Danh sách sẽ mất khi đóng app.'); }
  for (const l of los) if (l.job.loai === 'DANG' || l.job.loai === 'CHO') { l.job.loai = 'CHO'; }
  render();
  const go = new Go();
  window.onMVReady = async () => {
    await MV.init(PROXY, localStorage.getItem('mv_learned') || '', localStorage.getItem('mv_override') || '');
    ready = true;
    $('#loading').hidden = true;
    for (const l of los) if (l.job.loai === 'CHO') enqueue(l);
    if (pendingFiles) { const f = pendingFiles; pendingFiles = null; receive(f); }
    autoRecheck();
  };
  try {
    const t0 = Date.now();
    const slow = setTimeout(() => { $('#loadTxt').textContent = 'Đang tải bộ xử lý (chỉ lần đầu, khoảng 5 MB)…'; }, 1500);
    let inst;
    if (WebAssembly.instantiateStreaming) {
      try { inst = await WebAssembly.instantiateStreaming(fetch('mv.wasm'), go.importObject); } catch (e) { inst = null; }
    }
    if (!inst) inst = await WebAssembly.instantiate(await (await fetch('mv.wasm')).arrayBuffer(), go.importObject);
    clearTimeout(slow);
    go.run(inst.instance);
    console.log('wasm', Date.now() - t0, 'ms');
  } catch (e) {
    $('#loadTxt').textContent = 'Không tải được bộ xử lý: ' + e.message + '. Kiểm tra mạng rồi mở lại app.';
    $('#loading').querySelector('.spin').hidden = true;
  }
}

// ---------- Nhận file ----------
$('#pick').addEventListener('change', async (e) => {
  const fs = [...e.target.files];
  e.target.value = '';
  if (fs.length) receive(fs);
});

async function receive(files) {
  if (!ready) { pendingFiles = (pendingFiles || []).concat(files); toast('Đang tải bộ xử lý, sẽ đọc file ngay khi xong…'); return; }
  showRecv(`Đang đọc ${files.length} file…`);
  const items = [];
  for (const f of files) items.push({ name: f.name, data: new Uint8Array(await f.arrayBuffer()) });
  let r;
  try { r = JSON.parse(await MV.intake(items)); } catch (e) { showRecv('Không đọc được file: ' + esc(e.message)); return; }
  let added = 0, updated = 0;
  for (const it of r.items) {
    const tk = it.tk;
    const key = tk.SoTK || ('f' + Date.now() + Math.random().toString(36).slice(2, 6));
    const old = los.find((l) => l.key === key || (l.job.soGoc && l.job.soGoc === tk.SoTK));
    let l;
    if (old) { l = old; l.job.tk = tk; l.job.loai = 'CHO'; l.job.chiTiet = 'Đang chờ tra lại…'; l.job.soGoc = ''; updated++; }
    else { l = { key, added: Date.now(), file: it.name, job: { tk, file: tk.File, loai: 'CHO', chiTiet: 'Đang chờ tra…' } }; los.unshift(l); added++; }
    if (it.err) {
      // file không đọc được (vd XML ECUS đã mã hóa): lấy sẵn số tờ khai từ tên file để bấm "Sửa & tra lại" cho nhanh
      if (!tk.SoTK) { const m = (it.name || '').match(/(?:^|\D)(\d{12})(?:\D|$)/); if (m) tk.SoTK = m[1]; }
      l.job.loai = 'LOI'; l.job.chiTiet = it.err.replace(/[.\s]*$/, '.') + (tk.SoTK ? ' Bấm "Sửa & tra lại" để nhập mã số thuế và ngày tờ khai.' : ''); dbPut(l); continue;
    }
    dbPut(l);
    enqueue(l);
  }
  let html = `<button class="x" onclick="this.parentNode.hidden=true">✕</button>Đã nhận <b>${r.items.length}</b> tờ khai từ ${files.length} file`;
  if (updated) html += ` (${updated} lô đã có, đang tra lại)`;
  const sk = r.skipped || [];
  if (sk.length) html += `, bỏ qua ${sk.length}:<ul>${sk.slice(0, 20).map((s) => `<li>${esc(s.name)}: ${esc(s.reason)}</li>`).join('')}${sk.length > 20 ? `<li>… và ${sk.length - 20} file khác</li>` : ''}</ul>`;
  showRecv(html);
  render();
}
function showRecv(html) { const r = $('#recv'); r.innerHTML = html; r.hidden = false; }

// ---------- Hàng đợi tra cứu ----------
function enqueue(l) {
  if (queue.includes(l)) return;
  l.job.loai = 'CHO';
  queue.push(l);
  batchTotal++;
  pump();
  render();
}
function pump() {
  while (ready && running < WORKERS && queue.length) {
    const l = queue.shift();
    running++;
    run(l).finally(() => { running--; batchDone++; if (!queue.length && !running) { batchTotal = batchDone = 0; } pump(); render(); });
  }
  bar();
}
async function run(l) {
  const wasChua = l.job.trangThai && l.job.trangThai.trim().toLowerCase() !== 'thông quan';
  l.job.loai = 'DANG'; l.job.chiTiet = 'Đang tra cứu…';
  render();
  const inp = { tk: l.job.tk, maHQ: l.job.maHQ || '', soGoc: l.job.soGoc || '', trangThai: l.job.trangThai || '', lan: l.job.lan || 0 };
  let out;
  try { out = await MV.process(JSON.stringify(inp)); } catch (e) { l.job.loai = 'LOI'; l.job.chiTiet = 'Lỗi: ' + e.message; dbPut(l); return; }
  const j = JSON.parse(out.job);
  j.lan = (l.job.lan || 0) + 1;
  if (out.pdf) { l.pdf = new Blob([out.pdf], { type: 'application/pdf' }); }
  if (out.page) l.page = out.page;
  if (wasChua && j.loai === 'OK') { j.moi = true; j.chiTiet = 'VỪA THÔNG QUAN, đã lấy mã vạch. ' + j.chiTiet; notify(j.tk.SoTK); }
  j.checked = Date.now();
  // số tờ khai đổi đuôi (sửa/chuyển kiểm): đổi khóa sang số hiện hành
  if (j.tk.SoTK && j.tk.SoTK !== l.key) {
    const dup = los.find((o) => o !== l && o.key === j.tk.SoTK);
    if (dup) { los = los.filter((o) => o !== dup); }
    await dbDel(l.key).catch(() => {});
    l.key = j.tk.SoTK;
  }
  l.job = j;
  await dbPut(l);
  try { localStorage.setItem('mv_learned', MV.learned()); } catch (e) {}
  if (j.loai === 'LOI_TRANG') banner('taichinhcong.com đang lỗi hoặc không truy cập được. App sẽ tự tra lại sau.');
  else if (j.loai !== 'LOI') banner('');
}
function bar() {
  const b = $('#bar');
  if (!batchTotal) { b.hidden = true; return; }
  b.hidden = false;
  $('#barTxt').textContent = `Đang tra ${Math.min(batchDone + 1, batchTotal)}/${batchTotal}`;
  $('#barI').style.width = Math.round((batchDone / batchTotal) * 100) + '%';
}

// Tự kiểm tra lại lô chưa thông quan khi app đang mở (iPhone/Android không cho chạy nền khi đã đóng app).
function due(l) { return ['CHUA_TKTQ', 'LOI_TRANG'].includes(l.job.loai) && (Date.now() - (l.job.checked || 0)) > RECHECK_MIN * 60000; }
function autoRecheck() {
  if (!ready) return;
  const todo = los.filter(due);
  if (todo.length) { todo.forEach(enqueue); toast(`Đang tự kiểm tra lại ${todo.length} lô chưa thông quan…`); }
}
setInterval(autoRecheck, 60000);
document.addEventListener('visibilitychange', () => { if (!document.hidden) autoRecheck(); });

function notify(so) {
  toast('Lô ' + so + ' vừa thông quan, đã có mã vạch');
  try { navigator.vibrate && navigator.vibrate(200); } catch (e) {}
}

// ---------- Hiển thị ----------
function kind(l) { const t = l.job.loai; return t === 'OK' || (t === 'DA_QUA' && l.pdf) ? 'ok' : t === 'DA_QUA' ? 'qua' : t === 'CHUA_TKTQ' ? 'chua' : t === 'LOI' || t === 'LOI_TRANG' ? 'loi' : 'run'; }
function render() {
  const c = { all: los.length, ok: 0, chua: 0, loi: 0 };
  for (const l of los) { const k = kind(l); if (c[k] !== undefined) c[k]++; }
  $('#cAll').textContent = c.all; $('#cOk').textContent = c.ok; $('#cChua').textContent = c.chua; $('#cLoi').textContent = c.loi;
  const q = query.trim().toLowerCase();
  const show = los.filter((l) => (filter === 'all' || kind(l) === filter || (filter !== 'all' && kind(l) === 'run' && false)) &&
    (!q || (l.job.tk.SoTK || '').includes(q) || (l.job.tk.TenDN || '').toLowerCase().includes(q) || (l.file || '').toLowerCase().includes(q)));
  $('#empty').hidden = los.length > 0;
  $('#list').innerHTML = show.map(card).join('') + (los.length && !show.length ? '<li class="empty">Không có lô nào khớp.</li>' : '');
  bar();
}
function card(l) {
  const j = l.job, tk = j.tk || {};
  const busy = j.loai === 'CHO' || j.loai === 'DANG';
  const err = j.loai === 'LOI' || j.loai === 'LOI_TRANG';
  const luong = j.luong ? `<span>Luồng <b class="luong-${esc(j.luong)}">${esc(j.luong)}</b></span>` : '';
  const meta = [
    tk.NgayDK ? `<span>Ngày <b>${esc(tk.NgayDK.slice(0, 10))}</b></span>` : '',
    j.maHQ ? `<span>HQ <b>${esc(j.maHQ)}</b></span>` : '',
    luong,
    tk.SoKien ? `<span>${esc(tk.SoKien)}</span>` : '',
    tk.TrongLuong ? `<span>${esc(tk.TrongLuong)}</span>` : '',
  ].join('');
  let btns;
  if (l.pdf) btns = `<button class="pri" onclick="view('${l.key}')">Xem mã vạch</button><button onclick="share('${l.key}')">Gửi Zalo…</button>`;
  else if (err) btns = `<button class="pri" onclick="edit('${l.key}')">Sửa & tra lại</button><button onclick="again('${l.key}')" ${busy ? 'disabled' : ''}>Tra lại</button>`;
  else btns = `<button onclick="again('${l.key}')" ${busy ? 'disabled' : ''}>${busy ? 'Đang tra…' : 'Kiểm tra lại'}</button>`;
  const soGoc = j.soGoc && j.soGoc !== tk.SoTK ? `<small>Số trong file: ${esc(j.soGoc)}</small>` : '';
  return `<li class="card ${err ? 'err' : ''} ${j.moi ? 'new' : ''}">
    <div class="row1"><div class="so mono">${esc(tk.SoTK || '(chưa đọc được số TK)')}${soGoc}</div><span class="pill p-${esc(j.loai)}">${busy && j.loai === 'DANG' ? '<span class="spin" style="display:inline-block;width:11px;height:11px;vertical-align:-1px"></span> ' : ''}${LABEL[j.loai] || esc(j.loai)}</span></div>
    ${tk.TenDN ? `<div class="dn">${esc(tk.TenDN.toLocaleUpperCase('vi'))}</div>` : `<div class="dn" style="color:var(--muted)">${esc(l.file || '')}</div>`}
    ${meta ? `<div class="meta">${meta}</div>` : ''}
    ${j.chiTiet && (j.loai !== 'OK' || j.moi) ? `<div class="detail">${esc(shortDetail(j))}</div>` : ''}
    <div class="btns">${btns}<button class="more" aria-label="Thêm" onclick="more('${l.key}')">⋯</button></div>
  </li>`;
}
function shortDetail(j) {
  let s = j.chiTiet || '';
  s = s.replace(/\s*\(PDF tự vẽ\)/g, '').replace(/Đã lưu \d+\.pdf\s*/, '').replace(/\s*\[[^\]]*\]/g, '').replace(/\s*Đã thử thêm các số đuôi[^.]*\.[^.]*\./, '');
  return s.length > 260 ? s.slice(0, 260) + '…' : s;
}
const find = (k) => los.find((l) => l.key === k);

$('#chips').addEventListener('click', (e) => {
  const b = e.target.closest('button'); if (!b) return;
  filter = b.dataset.f;
  for (const x of $('#chips').children) x.classList.toggle('on', x === b);
  render();
});
$('#q').addEventListener('input', (e) => { query = e.target.value; render(); });

// ---------- Hành động trên một lô ----------
window.again = (k) => { const l = find(k); if (l) enqueue(l); };

function pdfFile(l) { return new File([l.pdf], (l.job.tk.SoTK || 'mavach') + '.pdf', { type: 'application/pdf' }); }
window.share = async (k) => {
  const l = find(k); if (!l || !l.pdf) return;
  const f = pdfFile(l);
  if (navigator.canShare && navigator.canShare({ files: [f] })) {
    try { await navigator.share({ files: [f] }); } catch (e) { if (e.name !== 'AbortError') toast('Không chia sẻ được: ' + e.message); }
  } else download(l);
};
function download(l) {
  const u = URL.createObjectURL(l.pdf);
  const a = document.createElement('a');
  a.href = u; a.download = pdfFile(l).name; document.body.appendChild(a); a.click(); a.remove();
  setTimeout(() => URL.revokeObjectURL(u), 60000);
}
window.dl = (k) => { const l = find(k); if (l && l.pdf) download(l); };
window.openPdf = (k) => {
  const l = find(k); if (!l || !l.pdf) return;
  const u = URL.createObjectURL(l.pdf);
  const w = window.open(u, '_blank');
  if (!w) download(l);
  setTimeout(() => URL.revokeObjectURL(u), 120000);
};

window.view = (k) => {
  const l = find(k); if (!l) return;
  const j = l.job;
  openSheet('Mã vạch ' + (j.tk.SoTK || ''), `<div class="viewer">
    <div class="vbtns"><button class="pri" onclick="share('${k}')">Gửi Zalo / Chia sẻ</button><button onclick="openPdf('${k}')">Mở PDF</button></div>
    ${l.page ? '<div class="vnote">Trang kết quả gốc từ taichinhcong.com (kéo để xem hết, có thể phóng to):</div><iframe id="vf" sandbox="allow-same-origin" referrerpolicy="no-referrer"></iframe>' : '<div class="vnote">Bấm "Mở PDF" để xem bản kê mã vạch.</div>'}
  </div>`, true);
  if (l.page) {
    const f = $('#vf');
    f.srcdoc = l.page.replace(/<head([^>]*)>/i, '<head$1><base href="https://www.taichinhcong.com/" target="_blank"><meta name="viewport" content="width=device-width"><style>body{margin:8px!important}img{max-width:100%;height:auto}table{max-width:100%}#printpagebutton,#downloadPDF,#btnQuayLai{display:none!important}</style>');
  }
};

window.more = (k) => {
  const l = find(k); if (!l) return;
  const j = l.job;
  openSheet('Lô ' + (j.tk.SoTK || l.file || ''), `<div class="menu">
    ${l.pdf ? `<button onclick="closeSheet();view('${k}')">Xem mã vạch</button><button onclick="closeSheet();share('${k}')">Gửi Zalo / Chia sẻ PDF</button><button onclick="closeSheet();dl('${k}')">Tải PDF về máy</button>` : ''}
    <button onclick="closeSheet();again('${k}')">Kiểm tra lại ngay</button>
    <button onclick="closeSheet();edit('${k}')">Sửa thông tin (MST, mã HQ…) rồi tra lại</button>
    <button class="danger" onclick="del('${k}')">Xóa lô này</button>
    <p>${esc(j.chiTiet || '')}</p>
    <p>File: ${esc(l.file || j.file || '')}${j.stamp ? ' · Tra lúc ' + esc(j.stamp) : ''}${j.tk.MST ? ' · MST ' + esc(j.tk.MST) : ''}</p>
  </div>`);
};
window.del = async (k) => {
  if (!confirm('Xóa lô này khỏi điện thoại?')) return;
  closeSheet();
  los = los.filter((l) => l.key !== k);
  await dbDel(k);
  render();
};

// ---------- Nhập tay / sửa ----------
function hqOptions() {
  let m = {};
  try { m = JSON.parse(MV.hqList()); } catch (e) {}
  return Object.keys(m).sort().map((n) => `<option value="${esc(m[n][0])}">${esc(n)}</option>`).join('');
}
function isoToVN(iso) { const [y, m, d] = iso.split('-'); return `${d}/${m}/${y}`; }
function form(title, tk, maHQ, onOK) {
  openSheet(title, `<form id="f">
    <label class="field"><span>Số tờ khai (12 số)</span><input name="so" class="mono" inputmode="numeric" pattern="\\d{12}" maxlength="12" required value="${esc(tk.SoTK || '')}"></label>
    <label class="field"><span>Mã số thuế doanh nghiệp</span><input name="mst" class="mono" inputmode="numeric" required value="${esc(tk.MST || '')}"><em>10 hoặc 13 số, gõ liền (vd 0700651053001)</em></label>
    <label class="field"><span>Ngày đăng ký tờ khai</span><input name="ngay" type="date" required value="${esc(tk.NgayISO || '')}"></label>
    <label class="field"><span>Mã hải quan${tk.TenHQ ? ' (chi cục trên tờ khai: ' + esc(tk.TenHQ) + ')' : ''}</span><input name="hq" class="mono" list="hqs" autocapitalize="characters" placeholder="vd 28NJ, để trống nếu chưa biết" value="${esc(maHQ || '')}"><datalist id="hqs">${ready ? hqOptions() : ''}</datalist><em>Để trống thì app tự đoán theo tên chi cục.</em></label>
    <button class="wide" type="submit">Lấy mã vạch</button>
  </form>`);
  $('#f').addEventListener('submit', (e) => {
    e.preventDefault();
    const f = e.target;
    const so = f.so.value.replace(/\D/g, ''), mst = f.mst.value.replace(/\D/g, ''), ngay = f.ngay.value, hq = f.hq.value.trim().toUpperCase();
    if (so.length !== 12) { toast('Số tờ khai phải đủ 12 số'); return; }
    if (mst.length !== 10 && mst.length !== 13) { toast('Mã số thuế phải 10 hoặc 13 số'); return; }
    if (!tk.TenHQ && !hq) { toast('Tờ khai nhập tay cần mã hải quan (vd 28NJ)'); return; }
    closeSheet();
    onOK({ ...tk, SoTK: so, MST: mst, NgayISO: ngay, NgayDK: isoToVN(ngay) }, hq);
  });
}
// ---------- Dán file từ Zalo (iPhone: phím tắt "Gửi sang Mã vạch" chép file dạng base64 vào bộ nhớ tạm) ----------
const IOS = /iPhone|iPad|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
if (IOS) { $('#btnPaste').hidden = false; $('.actions').classList.add('three'); }
function sniffName(b, i) {
  const n = 'Zalo_' + (i + 1);
  if (b[0] === 0x25 && b[1] === 0x50 && b[2] === 0x44 && b[3] === 0x46) return n + '.pdf';
  if (b[0] === 0xd0 && b[1] === 0xcf && b[2] === 0x11 && b[3] === 0xe0) return n + '.xls';
  if (b[0] === 0x37 && b[1] === 0x7a && b[2] === 0xbc && b[3] === 0xaf) return n + '.7z';
  if (b[0] === 0x50 && b[1] === 0x4b) {
    const tail = new TextDecoder('latin1').decode(b.subarray(Math.max(0, b.length - 65536)));
    return n + (tail.includes('xl/workbook') || tail.includes('[Content_Types].xml') && tail.includes('xl/') ? '.xlsx' : '.zip');
  }
  // XML tờ khai (có thể có BOM hoặc khoảng trắng đầu)
  const head = new TextDecoder('utf-8').decode(b.subarray(0, 200)).replace(/^\uFEFF/, '').trimStart();
  if (head.startsWith('<?xml') || /^<[A-Za-z_]/.test(head)) return n + '.xml';
  if (b[0] === 0xff && b[1] === 0xfe || b[0] === 0xfe && b[1] === 0xff) return n + '.xml'; // XML UTF-16
  return null; // không phải Excel/PDF/XML/zip/7z
}
// Giải base64 chịu được: xuống dòng/khoảng trắng bất kỳ, base64 url-safe, thiếu dấu =, tiền tố data:.
function b64bytes(str) {
  let b = str.replace(/^data:[^,]*,/, '').replace(/\s+/g, '').replace(/-/g, '+').replace(/_/g, '/');
  if (!b || /[^A-Za-z0-9+/=]/.test(b)) return null;
  b = b.replace(/=+$/, '');
  if (b.length % 4 === 1) b = b.slice(0, -1); // bị cắt giữa chừng: bỏ ký tự lẻ để còn báo "chép thiếu"
  b += '='.repeat((4 - (b.length % 4)) % 4);
  let bin; try { bin = atob(b); } catch (e) { return null; }
  const u = new Uint8Array(bin.length); for (let k = 0; k < bin.length; k++) u[k] = bin.charCodeAt(k);
  return u;
}
function zipComplete(u) { // file zip/xlsx đầy đủ phải có "PK\x05\x06" (mục lục cuối file)
  for (let i = u.length - 22; i >= Math.max(0, u.length - 66000); i--) if (u[i] === 0x50 && u[i + 1] === 0x4b && u[i + 2] === 0x05 && u[i + 3] === 0x06) return true;
  return false;
}
const asText = (u) => new TextDecoder('utf-8').decode(u.subarray(0, 600)).replace(/^\uFEFF/, '').trim();
// Trả về {files, links, bad}: files hợp lệ; links = đường link (Zalo có thể chia sẻ link thay vì file); bad = mô tả phần không dùng được.
function decodeClip(text) {
  const out = { files: [], links: [], bad: [] };
  const take = (u, i) => {
    const t = asText(u);
    if (/^https?:\/\/\S+$/.test(t)) { out.links.push(t); return true; }
    const nm = sniffName(u, i);
    if (!nm) return false;
    if (u[0] === 0x50 && u[1] === 0x4b && !zipComplete(u)) { out.bad.push(`file bị chép thiếu, chỉ nhận được ${Math.round(u.length / 1024)} KB (file gốc lớn hơn)`); return true; }
    out.files.push(new File([u], nm));
    return true;
  };
  const raw = (text || '').trim();
  if (/^https?:\/\/\S+$/.test(raw)) { out.links.push(raw); return out; }
  // 1) cả bộ nhớ tạm là một file (bỏ mọi xuống dòng)
  const whole = b64bytes(raw);
  if (whole && whole.length > 60 && take(whole, 0)) return out;
  // 2) nhiều file: mỗi file một dòng (hoặc nhóm dòng 64/76 ký tự)
  const lines = raw.split(/\r?\n/).map((x) => x.trim()).filter(Boolean);
  const chunks = []; let cur = '';
  for (const ln of lines) { cur += ln; if (ln.length !== 76 && ln.length !== 64) { chunks.push(cur); cur = ''; } }
  if (cur) chunks.push(cur);
  chunks.forEach((c, i) => {
    const u = b64bytes(c);
    if (!u || u.length < 60) { if (c.length > 20) out.bad.push(`dòng ${i + 1} không phải base64`); return; }
    if (!take(u, i)) out.bad.push(`phần ${i + 1} không phải Excel/PDF/XML/zip (bắt đầu bằng "${Array.from(u.subarray(0, 4)).map((x) => x.toString(16).padStart(2, '0')).join(' ')}")`);
  });
  return out;
}
// Zalo có thể chia sẻ đường link tải file: tải qua trạm chuyển tiếp của app
async function fetchLink(u, i) {
  const r = await fetch('dl?u=' + encodeURIComponent(u));
  if (!r.ok) throw new Error((await r.text()).slice(0, 120) || ('mã ' + r.status));
  const b = new Uint8Array(await r.arrayBuffer());
  let nm = decodeURIComponent((u.split('?')[0].split('/').pop() || ''));
  if (!/\.(xlsx|xlsm|xls|pdf|xml|zip|7z)$/i.test(nm)) nm = sniffName(b, i);
  if (!nm) throw new Error('file tải về không phải tờ khai');
  return new File([b], nm);
}
$('#btnPaste').addEventListener('click', async () => {
  let t = '';
  try { t = await navigator.clipboard.readText(); } catch (e) { toast('iPhone chưa cho đọc bộ nhớ tạm, hãy bấm "Dán" khi iPhone hỏi'); return; }
  const tt = (t || '').trim();
  const r = decodeClip(tt);
  for (let i = 0; i < r.links.length; i++) {
    try { r.files.push(await fetchLink(r.links[i], i)); } catch (e) { r.bad.push('không tải được link ' + r.links[i].slice(0, 60) + ': ' + e.message); }
  }
  if (!r.files.length) {
    let msg;
    if (!tt) msg = 'Bộ nhớ tạm đang trống. Trong Zalo mở file tờ khai → Chia sẻ → "Gửi sang Mã vạch" trước, rồi quay lại bấm Dán từ Zalo.';
    else if (tt.length < 200 && !r.links.length) msg = 'Bộ nhớ tạm đang chứa chữ ("' + tt.slice(0, 40) + (tt.length > 40 ? '…' : '') + '"), không phải file tờ khai. Hãy gửi lại file từ Zalo bằng phím tắt "Gửi sang Mã vạch".';
    else msg = 'Không lấy được file từ bộ nhớ tạm (' + tt.length.toLocaleString('vi') + ' ký tự): ' + (r.bad.join('; ') || 'nội dung không phải file tờ khai') + '. Hãy chụp màn hình này gửi cho người hỗ trợ.';
    showRecv(`<button class="x" onclick="this.parentNode.hidden=true">✕</button><b>Dán từ Zalo chưa được</b><ul><li>${esc(msg)}</li></ul>`);
    return;
  }
  await receive(r.files);
  if (r.bad.length) toast('Bỏ qua: ' + r.bad.join('; '), 8000);
  try { await navigator.clipboard.writeText(''); } catch (e) {}
});

$('#btnManual').addEventListener('click', () => {
  form('Nhập tay tờ khai', {}, '', (tk, hq) => {
    tk.File = 'Nhập tay'; tk.LaTKTQ = true;
    let l = find(tk.SoTK);
    if (!l) { l = { key: tk.SoTK, added: Date.now(), file: 'Nhập tay', job: { tk, loai: 'CHO' } }; los.unshift(l); }
    l.job.tk = tk; l.job.maHQ = hq; l.job.soGoc = '';
    dbPut(l); enqueue(l);
  });
});
window.edit = (k) => {
  const l = find(k); if (!l) return;
  form('Sửa thông tin lô', l.job.tk || {}, l.job.maHQ || '', async (tk, hq) => {
    if (tk.SoTK !== l.key) { await dbDel(l.key).catch(() => {}); los = los.filter((o) => o === l || o.key !== tk.SoTK); l.key = tk.SoTK; }
    l.job.tk = tk; l.job.maHQ = hq; l.job.soGoc = '';
    dbPut(l); enqueue(l);
  });
};

// ---------- Menu chung ----------
$('#btnMenu').addEventListener('click', () => {
  const nChua = los.filter((l) => l.job.loai === 'CHUA_TKTQ' || l.job.loai === 'LOI_TRANG').length;
  const nOld = los.filter((l) => Date.now() - (l.added || 0) > 7 * 86400000).length;
  openSheet('Tùy chọn', `<div class="menu">
    <button onclick="closeSheet();recheckAll()">Kiểm tra lại ${nChua} lô chưa thông quan</button>
    <button onclick="closeSheet();shareAll()">Gửi tất cả PDF mã vạch đang lọc…</button>
    <button class="danger" onclick="clearOld()">Xóa lô cũ hơn 7 ngày (${nOld})</button>
    <button onclick="closeSheet();siteCheck()">Kiểm tra trang taichinhcong.com</button>
    <button onclick="closeSheet();help()">📖 Hướng dẫn cài app và gửi file từ Zalo</button>
    <p>App tự kiểm tra lại lô chưa thông quan mỗi ${RECHECK_MIN} phút khi đang mở. Dữ liệu và PDF chỉ lưu trong điện thoại này.</p>
    <p>Phiên bản ${ready ? esc(MV.version) : '…'}</p>
  </div>`);
});
window.recheckAll = () => { const t = los.filter((l) => l.job.loai === 'CHUA_TKTQ' || l.job.loai === 'LOI_TRANG'); t.forEach(enqueue); toast(t.length ? `Đang kiểm tra lại ${t.length} lô…` : 'Không có lô nào chưa thông quan'); };
window.clearOld = async () => {
  const old = los.filter((l) => Date.now() - (l.added || 0) > 7 * 86400000);
  if (!old.length) { toast('Không có lô cũ'); return; }
  if (!confirm(`Xóa ${old.length} lô cũ hơn 7 ngày?`)) return;
  closeSheet();
  for (const l of old) await dbDel(l.key);
  los = los.filter((l) => !old.includes(l));
  render();
};
window.shareAll = async () => {
  const show = los.filter((l) => l.pdf && (filter === 'all' || kind(l) === filter));
  if (!show.length) { toast('Chưa có PDF mã vạch nào'); return; }
  const files = show.map(pdfFile);
  if (navigator.canShare && navigator.canShare({ files })) {
    try { await navigator.share({ files }); } catch (e) { if (e.name !== 'AbortError') toast('Không chia sẻ được: ' + e.message); }
  } else show.forEach(download);
};
window.siteCheck = async () => {
  if (!ready) return;
  toast('Đang kiểm tra trang…');
  try { const s = JSON.parse(await MV.siteCheck()); toast(s.ok ? 'taichinhcong.com hoạt động bình thường' : 'Trang đang lỗi: ' + s.msg); banner(s.ok ? '' : 'taichinhcong.com: ' + s.msg); } catch (e) { toast('Lỗi: ' + e.message); }
};
window.help = () => {
  const step = (arr) => '<ol class="hsteps">' + arr.map((x) => `<li>${x}</li>`).join('') + '</ol>';
  const card = (t, body) => `<section class="hcard"><h3>${t}</h3>${body}</section>`;
  const iosInstall = card('📲 Cài app lên màn hình chính', step(['Mở link app bằng <b>Safari</b>', 'Bấm nút <b>Chia sẻ</b> (ô vuông có mũi tên)', 'Chọn <b>Thêm vào MH chính</b> → <b>Thêm</b>']));
  const andInstall = card('📲 Cài app lên màn hình chính', step(['Mở link app bằng <b>Chrome</b>', 'Bấm <b>⋮</b> ở góc trên', 'Chọn <b>Thêm vào màn hình chính</b>']));
  const andZalo = card('💬 Gửi file từ Zalo', step(['Trong Zalo, mở file tờ khai → bấm <b>Chia sẻ</b>', 'Chọn <b>Mã vạch</b>. Xong!']));
  const iosMake = card('⚙️ Làm phím tắt (chỉ làm 1 lần)', step([
    'Mở app <b>Phím tắt</b> → bấm <b>＋</b> (nếu có màn hình hỏi thì bấm <b>Sửa</b>)',
    'Bấm <b>ⓘ</b> → bật <b>Hiển thị trong Bảng chia sẻ</b>',
    'Bấm <b>Thêm tác vụ</b>, gõ <b>base64</b>, chọn <b>Mã hóa</b>. Bấm mũi tên → <b>Dấu xuống dòng: Không có</b>',
    'Thêm tác vụ <b>Sao chép vào bộ nhớ tạm</b>',
    'Đặt tên <b>Gửi sang Mã vạch</b> → <b>Xong</b>',
  ]) + '<p class="hnote">Nếu có sẵn tác vụ khác (như "Lấy bộ nhớ tạm") thì vuốt sang trái để xóa.</p>');
  const iosUse = card('💬 Gửi file từ Zalo (mỗi lần)', step(['Trong Zalo, mở file tờ khai → bấm <b>Chia sẻ</b> → chọn <b>Gửi sang Mã vạch</b>', 'Mở app <b>Mã vạch</b>', 'Bấm <b>Dán từ Zalo</b> → bấm <b>Dán</b>']));
  const body = IOS
    ? iosInstall + iosMake + iosUse + `<details class="hmore"><summary>Hướng dẫn cho Android</summary>${andInstall}${andZalo}</details>`
    : andInstall + andZalo + `<details class="hmore"><summary>Hướng dẫn cho iPhone</summary>${iosInstall}${iosMake}${iosUse}</details>`;
  openSheet('Hướng dẫn', body);
};

// ---------- Khung trượt, thông báo ----------
function openSheet(title, html, flush) {
  $('#sheetTitle').textContent = title;
  const b = $('#sheetBody');
  b.innerHTML = html;
  b.classList.toggle('flush', !!flush);
  $('#sheet').hidden = false;
}
window.closeSheet = () => { $('#sheet').hidden = true; $('#sheetBody').innerHTML = ''; };
$('#sheet').addEventListener('click', (e) => { if (e.target.closest('[data-close]')) closeSheet(); });
let tt;
function toast(s, ms = 3500) { const t = $('#toast'); t.textContent = s; t.hidden = false; clearTimeout(tt); tt = setTimeout(() => (t.hidden = true), ms); }
function banner(s) { const b = $('#banner'); b.textContent = s; b.hidden = !s; }

// ---------- File chia sẻ từ app khác (Android: Zalo → Chia sẻ → Mã vạch) ----------
async function takeShared() {
  if (!location.search.includes('share=1')) return;
  history.replaceState(null, '', location.pathname);
  try {
    const c = await caches.open('share-inbox');
    const keys = await c.keys();
    const files = [];
    for (const k of keys) {
      const r = await c.match(k);
      files.push(new File([await r.blob()], decodeURIComponent(r.headers.get('X-Name') || 'file'), { type: r.headers.get('Content-Type') || '' }));
      await c.delete(k);
    }
    if (files.length) receive(files);
  } catch (e) { toast('Không nhận được file chia sẻ: ' + e.message); }
}

// Tự cập nhật: khi có bản mới thì tải lại app một lần (khỏi phải tắt hẳn app).
if ('serviceWorker' in navigator) {
  const hadCtl = !!navigator.serviceWorker.controller;
  let reloaded = false;
  navigator.serviceWorker.addEventListener('controllerchange', () => { if (hadCtl && !reloaded && !running && !queue.length) { reloaded = true; location.reload(); } });
  navigator.serviceWorker.register('sw.js').then((reg) => {
    const chk = () => reg.update().catch(() => {});
    document.addEventListener('visibilitychange', () => { if (!document.hidden) chk(); });
    setInterval(chk, 30 * 60000);
  }).catch(() => {});
}
boot().then(takeShared);
