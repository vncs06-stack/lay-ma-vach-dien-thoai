// Trạm chuyển tiếp tới taichinhcong.com (trang này không cho trình duyệt gọi thẳng từ trang khác).
// Chỉ chuyển tiếp tới đúng taichinhcong.com, chỉ GET/POST, không lưu gì.
const ORIGIN = 'https://www.taichinhcong.com/';
const ALLOW = /^(Home\/MaVachKVGS|MaVachHangLe\.aspx|Ma_DVHQ_01072025\.html|)$/;

export async function onRequest({ request, params }) {
  const p = (params.path || []).join('/');
  if (!ALLOW.test(p)) return new Response('not allowed', { status: 403 });
  if (request.method !== 'GET' && request.method !== 'POST') return new Response('method', { status: 405 });
  const src = new URL(request.url);
  const init = {
    method: request.method,
    headers: { 'User-Agent': 'Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/131 Mobile Safari/537.36', 'Accept': 'text/html,*/*', 'Accept-Language': 'vi-VN,vi;q=0.9' },
    redirect: 'follow',
  };
  if (request.method === 'POST') {
    init.body = await request.text();
    init.headers['Content-Type'] = 'application/x-www-form-urlencoded';
  }
  let r;
  try {
    r = await fetch(ORIGIN + p + src.search, init);
  } catch (e) {
    return new Response('upstream error: ' + e, { status: 502 });
  }
  const h = new Headers({ 'Content-Type': r.headers.get('Content-Type') || 'text/html; charset=utf-8', 'Cache-Control': 'no-store' });
  const ra = r.headers.get('Retry-After'); if (ra) h.set('Retry-After', ra);
  return new Response(r.body, { status: r.status, headers: h });
}
