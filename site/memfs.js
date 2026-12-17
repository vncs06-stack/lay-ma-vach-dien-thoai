// Bộ nhớ file tạm cho phần Go (WebAssembly) chạy trong trình duyệt: chỉ cần những lệnh Go dùng.
(() => {
  const S_DIR = 0o40000, S_REG = 0o100000;
  const C = { O_WRONLY: 1, O_RDWR: 2, O_CREAT: 64, O_EXCL: 128, O_TRUNC: 512, O_APPEND: 1024, O_DIRECTORY: 65536 };
  const nodes = new Map(); // path -> {dir, data(Uint8Array), size, mode, mtime, ino}
  let inoN = 1;
  const now = () => Date.now();
  nodes.set('/', { dir: true, mode: S_DIR | 0o755, mtime: now(), ino: inoN++ });
  const fds = new Map(); let fdN = 10;
  const err = (code) => { const e = new Error(code); e.code = code; return e; };
  const norm = (p) => { const out = []; for (const s of String(p).split('/')) { if (!s || s === '.') continue; if (s === '..') out.pop(); else out.push(s); } return '/' + out.join('/'); };
  const parent = (p) => p === '/' ? '/' : (p.substring(0, p.lastIndexOf('/')) || '/');
  const statOf = (n) => ({ dev: 1, ino: n.ino, mode: n.mode, nlink: 1, uid: 0, gid: 0, rdev: 0, size: n.dir ? 0 : n.size, blksize: 4096, blocks: Math.ceil((n.size || 0) / 512), atimeMs: n.mtime, mtimeMs: n.mtime, ctimeMs: n.mtime, isDirectory: () => !!n.dir });
  const grow = (n, len) => { if (n.data.length < len) { const b = new Uint8Array(Math.max(len, n.data.length * 2, 1024)); b.set(n.data.subarray(0, n.size)); n.data = b; } };
  const dec = new TextDecoder('utf-8'); let outBuf = '';
  const con = (buf) => { outBuf += dec.decode(buf); const nl = outBuf.lastIndexOf('\n'); if (nl != -1) { console.log(outBuf.substring(0, nl)); outBuf = outBuf.substring(nl + 1); } return buf.length; };
  const wr = (fd, buf, offset, length, position) => {
    if (fd === 1 || fd === 2) return con(buf.subarray(offset, offset + length));
    const f = fds.get(fd); if (!f) throw err('EBADF');
    const n = f.node; let pos = position == null ? (f.append ? n.size : f.pos) : position;
    grow(n, pos + length); n.data.set(buf.subarray(offset, offset + length), pos);
    pos += length; if (pos > n.size) n.size = pos; if (position == null) f.pos = pos; n.mtime = now();
    return length;
  };
  const ops = {
    open(p, flags, mode) {
      p = norm(p); let n = nodes.get(p);
      if (n && (flags & C.O_CREAT) && (flags & C.O_EXCL)) throw err('EEXIST');
      if (!n) {
        if (!(flags & C.O_CREAT)) throw err('ENOENT');
        const par = nodes.get(parent(p)); if (!par || !par.dir) throw err('ENOENT');
        n = { dir: false, data: new Uint8Array(0), size: 0, mode: S_REG | (mode & 0o777), mtime: now(), ino: inoN++ }; nodes.set(p, n);
      }
      if (n.dir && (flags & 3)) throw err('EISDIR');
      if (!n.dir && (flags & C.O_TRUNC)) { n.size = 0; n.data = new Uint8Array(0); }
      const fd = fdN++; fds.set(fd, { node: n, path: p, pos: 0, append: !!(flags & C.O_APPEND) }); return fd;
    },
    close(fd) { fds.delete(fd); },
    fstat(fd) { const f = fds.get(fd); if (!f) throw err('EBADF'); return statOf(f.node); },
    stat(p) { const n = nodes.get(norm(p)); if (!n) throw err('ENOENT'); return statOf(n); },
    lstat(p) { return ops.stat(p); },
    read(fd, buf, offset, length, position) {
      const f = fds.get(fd); if (!f) throw err('EBADF'); const n = f.node; if (n.dir) throw err('EISDIR');
      const pos = position == null ? f.pos : position; const k = Math.max(0, Math.min(length, n.size - pos));
      if (k > 0) buf.set(n.data.subarray(pos, pos + k), offset);
      if (position == null) f.pos = pos + k; return k;
    },
    write: wr,
    mkdir(p, mode) { p = norm(p); if (nodes.has(p)) throw err('EEXIST'); const par = nodes.get(parent(p)); if (!par || !par.dir) throw err('ENOENT'); nodes.set(p, { dir: true, mode: S_DIR | (mode & 0o777), mtime: now(), ino: inoN++ }); },
    readdir(p) { p = norm(p); const n = nodes.get(p); if (!n) throw err('ENOENT'); if (!n.dir) throw err('ENOTDIR'); const pre = p === '/' ? '/' : p + '/'; const out = []; for (const k of nodes.keys()) if (k !== p && k.startsWith(pre) && !k.substring(pre.length).includes('/')) out.push(k.substring(pre.length)); return out; },
    unlink(p) { p = norm(p); const n = nodes.get(p); if (!n) throw err('ENOENT'); if (n.dir) throw err('EISDIR'); nodes.delete(p); },
    rmdir(p) { p = norm(p); const n = nodes.get(p); if (!n) throw err('ENOENT'); if (ops.readdir(p).length) throw err('ENOTEMPTY'); nodes.delete(p); },
    rename(a, b) { a = norm(a); b = norm(b); const n = nodes.get(a); if (!n) throw err('ENOENT'); if (n.dir) { for (const k of [...nodes.keys()]) if (k.startsWith(a + '/')) { nodes.set(b + k.substring(a.length), nodes.get(k)); nodes.delete(k); } } nodes.delete(a); nodes.set(b, n); },
    chmod() {}, fchmod() {}, chown() {}, fchown() {}, lchown() {}, utimes() {}, fsync() {},
    ftruncate(fd, len) { const f = fds.get(fd); if (!f) throw err('EBADF'); grow(f.node, len); f.node.size = len; },
    truncate(p, len) { const n = nodes.get(norm(p)); if (!n) throw err('ENOENT'); grow(n, len); n.size = len; },
    readlink() { throw err('EINVAL'); }, link() { throw err('ENOSYS'); }, symlink() { throw err('ENOSYS'); },
  };
  const fs = { constants: C, writeSync: (fd, buf) => wr(fd, buf, 0, buf.length, null) };
  for (const [k, f] of Object.entries(ops)) fs[k] = (...a) => { const cb = a.pop(); let r; try { r = f(...a); } catch (e) { cb(e.code ? e : Object.assign(e, { code: 'EIO' })); return; } cb(null, r); };
  globalThis.fs = fs;
})();
