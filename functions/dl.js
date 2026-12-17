// Tải file từ đường link Zalo (khi Zalo chia sẻ link thay vì file). Chỉ cho các tên miền của Zalo.
const OK_HOST = /(^|\.)(zdn\.vn|zadn\.vn|zalo\.me|zaloapp\.com|zalo\.vn)$/i;
export async function onRequestGet({ request }) {
  const u = new URL(request.url).searchParams.get('u') || '';
  let t;
  try { t = new URL(u); } catch (e) { return new Response('link không hợp lệ', { status: 400 }); }
  if (t.protocol !== 'https:' && t.protocol !== 'http:') return new Response('link không hợp lệ', { status: 400 });
  if (!OK_HOST.test(t.hostname)) return new Response('chỉ tải được link của Zalo (' + t.hostname + ')', { status: 403 });
  let r;
  try { r = await fetch(t.href, { redirect: 'follow', headers: { 'User-Agent': 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148' } }); }
  catch (e) { return new Response('không tải được: ' + e, { status: 502 }); }
  if (!r.ok) return new Response('Zalo trả về mã ' + r.status, { status: 502 });
  const len = +(r.headers.get('Content-Length') || 0);
  if (len > 40 * 1024 * 1024) return new Response('file quá lớn', { status: 413 });
  return new Response(r.body, { headers: { 'Content-Type': 'application/octet-stream', 'Cache-Control': 'no-store' } });
}
