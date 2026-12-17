# Máy chủ thử ở máy: phục vụ site/ và chuyển tiếp /tcc/* giống functions/tcc (Cloudflare).
import http.server, urllib.request, urllib.error, os, sys, re
ORIGIN = os.environ.get('TCC', 'https://www.taichinhcong.com/')
ALLOW = re.compile(r'^(Home/MaVachKVGS|MaVachHangLe\.aspx|Ma_DVHQ_01072025\.html|)$')
class H(http.server.SimpleHTTPRequestHandler):
    extensions_map = {**http.server.SimpleHTTPRequestHandler.extensions_map, '.wasm': 'application/wasm', '.webmanifest': 'application/manifest+json', '.js': 'text/javascript'}
    def __init__(s, *a, **k): super().__init__(*a, directory=sys.argv[2], **k)
    def proxy(s):
        p = s.path.split('/tcc/', 1)[1]
        path, _, q = p.partition('?')
        if not ALLOW.match(path): s.send_error(403); return
        body = s.rfile.read(int(s.headers.get('Content-Length') or 0)) if s.command == 'POST' else None
        req = urllib.request.Request(ORIGIN + p, data=body, method=s.command, headers={'User-Agent': 'Mozilla/5.0', 'Content-Type': 'application/x-www-form-urlencoded'})
        try:
            r = urllib.request.urlopen(req, timeout=60); code = r.status; data = r.read(); ct = r.headers.get('Content-Type', 'text/html')
        except urllib.error.HTTPError as e:
            code = e.code; data = e.read(); ct = 'text/html'
        except Exception as e:
            s.send_error(502, str(e)); return
        s.send_response(code); s.send_header('Content-Type', ct); s.send_header('Content-Length', str(len(data))); s.end_headers(); s.wfile.write(data)
    def do_GET(s):
        if '/tcc/' in s.path: return s.proxy()
        return super().do_GET()
    def do_POST(s):
        if '/tcc/' in s.path: return s.proxy()
        s.send_error(405)
http.server.ThreadingHTTPServer(('127.0.0.1', int(sys.argv[1])), H).serve_forever()
