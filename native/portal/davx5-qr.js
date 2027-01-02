// SPDX-License-Identifier: GPL-3.0-only
// Local DAVx⁵ login QR. Credentials never leave this module except as SVG
// modules drawn in the enrollment page. No network requests are made.

export const QR_TTL_MS = 900000;

const UNRESERVED = /^[A-Za-z0-9._~-]$/;

export function percentEncode(value) {
    let out = '';
    for (const char of String(value)) {
        if (UNRESERVED.test(char)) out += char;
        else {
            for (const byte of new TextEncoder().encode(char)) {
                out += '%' + byte.toString(16).toUpperCase().padStart(2, '0');
            }
        }
    }
    return out;
}

export function davOrigin(dav) {
    let url;
    try { url = new URL(dav); } catch { return null; }
    if (url.protocol !== 'https:' || url.username || url.password || url.search || url.hash) return null;
    if (url.pathname && url.pathname !== '/') return null;
    if (!url.hostname || url.hostname !== url.hostname.toLowerCase()) return null;
    return url;
}

export function davx5LoginUri(dav, username, password) {
    const url = davOrigin(dav);
    if (!url || typeof username !== 'string' || typeof password !== 'string') return '';
    if (!username || username.length > 254 || !password || password.length > 128) return '';
    if (/[\u0000-\u001f\u007f]/.test(username) || /[\u0000-\u001f\u007f]/.test(password)) return '';
    const host = url.port && url.port !== '443' ? `${url.hostname}:${url.port}` : url.hostname;
    const uri = `davx5://${percentEncode(username)}:${percentEncode(password)}@${host}/`;
    return uri.length <= 512 ? uri : '';
}

function qrSpec(n) {
    if (n <= 106) return {v: 5, data: 108, blocks: 1, parity: 26, centers: [6, 30]};
    if (n <= 192) return {v: 8, data: 194, blocks: 2, parity: 24, centers: [6, 24, 42]};
    if (n <= 271) return {v: 10, data: 274, blocks: 4, parity: 18, centers: [6, 28, 50]};
    return {v: 15, data: 523, blocks: 6, parity: 22, centers: [6, 26, 48, 70]};
}

function qrMul(a, b) {
    let x = a, r = 0;
    for (let i = 0; i < 8; i++) {
        if ((b >> i) & 1) r ^= x;
        x <<= 1;
        if (x >= 256) x ^= 0x11d;
    }
    return r;
}

function qrParity(data, degree) {
    const poly = [1];
    let root = 1;
    for (let i = 0; i < degree; i++) {
        poly.push(0);
        for (let j = 0; j < i + 1; j++) {
            const k = i + 1 - j;
            poly[k] ^= qrMul(poly[k - 1], root);
        }
        root = qrMul(root, 2);
    }
    const work = data.slice();
    for (let i = 0; i < degree; i++) work.push(0);
    for (let i = 0; i < data.length; i++) {
        const top = work[i];
        for (let j = 1; j < degree + 1; j++) work[i + j] ^= qrMul(poly[j], top);
    }
    return work.slice(data.length);
}

function qrBits(bits, value, n) {
    for (let i = 0; i < n; i++) bits.push((value >> (n - i - 1)) & 1);
}

function qrStream(uri, spec) {
    const payload = [];
    qrBits(payload, 4, 4);
    qrBits(payload, uri.length, spec.v < 10 ? 8 : 16);
    for (const byte of new TextEncoder().encode(uri)) qrBits(payload, byte, 8);
    qrBits(payload, 0, 4);
    const data = [];
    for (let i = 0; i < Math.floor(payload.length / 8); i++) {
        let value = 0;
        for (let j = 0; j < 8; j++) value = value * 2 + payload[i * 8 + j];
        data.push(value);
    }
    const pad = data.length;
    for (let i = pad; i < spec.data; i++) data.push((i - pad) % 2 === 0 ? 236 : 17);
    const short = Math.floor(spec.data / spec.blocks);
    const count = spec.blocks - spec.data % spec.blocks;
    const blocks = [], checks = [];
    let start = 0;
    for (let i = 0; i < spec.blocks; i++) {
        const stop = start + short + (i < count ? 0 : 1);
        const row = data.slice(start, stop);
        checks.push(qrParity(row, spec.parity));
        blocks.push(row);
        start = stop;
    }
    const stream = [];
    for (let i = 0; i < short + 1; i++) {
        for (const row of blocks) if (i < row.length) qrBits(stream, row[i], 8);
    }
    for (let i = 0; i < spec.parity; i++) {
        for (const row of checks) qrBits(stream, row[i], 8);
    }
    return stream;
}

function qrBch(value, bits, generator) {
    let r = value;
    for (let i = 0; i < bits; i++) {
        r <<= 1;
        if (r >= (1 << bits)) r ^= generator;
    }
    return (value << bits) | r;
}

function qrFormat(cells, n, mask) {
    const bits = qrBch(8 + mask, 10, 0x537) ^ 0x5412;
    for (let i = 0; i < 15; i++) {
        const b = (bits >> i) & 1;
        const j = i < 6 ? i : i + 1;
        if (i < 8) {
            cells[j * n + 8] = b;
            cells[8 * n + n - 1 - i] = b;
        } else {
            const x = i === 8 ? 7 : 14 - i;
            cells[8 * n + x] = b;
            cells[(n - 15 + i) * n + 8] = b;
        }
    }
    cells[(n - 8) * n + 8] = 1;
}

function qrDist(a, b) { return a > b ? a - b : b - a; }

function qrFixed(spec, n) {
    const cells = Array(n * n).fill(2);
    for (let i = 0; i < n; i++) {
        cells[6 * n + i] = 1 - i % 2;
        cells[i * n + 6] = 1 - i % 2;
    }
    for (let corner = 0; corner < 3; corner++) {
        const left = corner === 1 ? n - 8 : 0;
        const top = corner === 2 ? n - 8 : 0;
        for (let y = top; y < top + 8; y++) {
            for (let x = left; x < left + 8; x++) {
                const d = Math.max(qrDist(x, left === 0 ? 3 : n - 4), qrDist(y, top === 0 ? 3 : n - 4));
                cells[y * n + x] = d === 4 || d === 2 ? 0 : 1;
            }
        }
    }
    for (const y of spec.centers) {
        for (const x of spec.centers) {
            if ((x === 6 && (y === 6 || y === n - 7)) || (x === n - 7 && y === 6)) continue;
            for (let j = y - 2; j < y + 3; j++) {
                for (let i = x - 2; i < x + 3; i++) {
                    cells[j * n + i] = Math.max(qrDist(x, i), qrDist(y, j)) === 1 ? 0 : 1;
                }
            }
        }
    }
    if (spec.v >= 7) {
        const bits = qrBch(spec.v, 12, 0x1f25);
        for (let i = 0; i < 18; i++) {
            const x = n - 11 + i % 3;
            const y = Math.floor(i / 3);
            cells[y * n + x] = (bits >> i) & 1;
            cells[x * n + y] = (bits >> i) & 1;
        }
    }
    qrFormat(cells, n, 0);
    return cells;
}

function qrMask(x, y, m) {
    switch (m) {
        case 0: return (x + y) % 2 === 0;
        case 1: return y % 2 === 0;
        case 2: return x % 3 === 0;
        case 3: return (x + y) % 3 === 0;
        case 4: return (Math.floor(y / 2) + Math.floor(x / 3)) % 2 === 0;
        case 5: return x * y % 2 + x * y % 3 === 0;
        case 6: return (x * y % 2 + x * y % 3) % 2 === 0;
        default: return ((x + y) % 2 + x * y % 3) % 2 === 0;
    }
}

function qrScore(grid, n) {
    let score = 0, dark = 0;
    for (let i = 0; i < n; i++) {
        for (const transpose of [false, true]) {
            let prev = 2, run = 0, window = 0;
            for (let j = 0; j < n; j++) {
                const k = transpose ? j * n + i : i * n + j;
                const b = grid[k];
                if (!transpose) {
                    dark += b;
                    if (i > 0 && j > 0 && grid[k - 1] === b && grid[k - n] === b && grid[k - n - 1] === b) score += 3;
                }
                run = b === prev ? run + 1 : 1;
                prev = b;
                if (run === 5) score += 3;
                else if (run > 5) score += 1;
                window = (window * 2 + b) & 2047;
                if (j >= 10 && (window === 0x05d || window === 0x5d0)) score += 40;
            }
        }
    }
    return score + 10 * Math.floor(qrDist(dark * 20, n * n * 10) / (n * n));
}

export function qrMatrix(text) {
    if (typeof text !== 'string' || text.length === 0 || text.length > 512) return [];
    const spec = qrSpec(text.length);
    const n = 17 + spec.v * 4;
    const base = qrFixed(spec, n);
    const bits = qrStream(text, spec);
    let best = [], low = Infinity;
    for (let mask = 0; mask < 8; mask++) {
        const grid = base.slice();
        qrFormat(grid, n, mask);
        let at = 0, right = n - 1, up = true;
        while (right > 0) {
            if (right === 6) right = 5;
            for (let i = 0; i < n; i++) {
                const y = up ? n - 1 - i : i;
                for (const x of [right, right - 1]) {
                    const k = n * y + x;
                    if (grid[k] !== 2) continue;
                    const bit = at < bits.length ? bits[at] : 0;
                    grid[k] = qrMask(x, y, mask) ? 1 - bit : bit;
                    at++;
                }
            }
            if (right === 1) break;
            right -= 2;
            up = !up;
        }
        if (at < bits.length || at - bits.length > 7) return [];
        const score = qrScore(grid, n);
        if (score < low) {
            best = grid;
            low = score;
        }
    }
    return best;
}

export function loginQrSvg(uri) {
    if (!uri.startsWith('davx5://') || uri.startsWith('davx5://setup?') || uri.length > 512) return '';
    const spec = qrSpec(uri.length);
    const n = 17 + spec.v * 4;
    const cells = qrMatrix(uri);
    if (cells.length !== n * n) return '';
    const side = n + 8;
    let path = '';
    for (let y = 0; y < n; y++) {
        for (let x = 0; x < n; x++) {
            if (cells[y * n + x] === 1) path += `M${x + 4} ${y + 4}h1v1h-1z`;
        }
    }
    return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${side} ${side}" shape-rendering="crispEdges" role="img" aria-label="DAVx5 setup QR code"><rect width="100%" height="100%" fill="white"/><path fill="black" d="${path}"/></svg>`;
}

export function decodeLoginQr(svg) {
    const view = /viewBox="0 0 (\d+) \1"/.exec(svg);
    if (!view) return '';
    const side = Number(view[1]);
    const n = side - 8;
    if (n < 21) return '';
    const cells = Array(n * n).fill(0);
    const marks = /M(\d+) (\d+)h1v1h-1z/g;
    let match;
    while ((match = marks.exec(svg))) {
        const x = Number(match[1]) - 4, y = Number(match[2]) - 4;
        if (x < 0 || y < 0 || x >= n || y >= n) return '';
        cells[y * n + x] = 1;
    }
    let format = 0;
    for (let i = 0; i < 15; i++) {
        let bit;
        if (i < 6) bit = cells[i * n + 8];
        else if (i === 6) bit = cells[7 * n + 8];
        else if (i === 7) bit = cells[8 * n + 8];
        else if (i === 8) bit = cells[8 * n + 7];
        else bit = cells[8 * n + (14 - i)];
        format |= bit << i;
    }
    let mask = -1;
    for (let candidate = 0; candidate < 8; candidate++) {
        if ((qrBch(8 + candidate, 10, 0x537) ^ 0x5412) === format) mask = candidate;
    }
    if (mask < 0) return '';
    const version = (n - 17) / 4;
    const spec = qrSpec(version <= 5 ? 1 : version <= 8 ? 107 : version <= 10 ? 193 : 272);
    if (spec.v !== version) return '';
    const reserved = qrFixed(spec, n);
    const bits = [];
    let right = n - 1, up = true;
    while (right > 0) {
        if (right === 6) right = 5;
        for (let i = 0; i < n; i++) {
            const y = up ? n - 1 - i : i;
            for (const x of [right, right - 1]) {
                const k = n * y + x;
                if (reserved[k] !== 2) continue;
                const bit = cells[k];
                bits.push(qrMask(x, y, mask) ? 1 - bit : bit);
            }
        }
        if (right === 1) break;
        right -= 2;
        up = !up;
    }
    const short = Math.floor(spec.data / spec.blocks);
    const count = spec.blocks - spec.data % spec.blocks;
    const sizes = [];
    for (let i = 0; i < spec.blocks; i++) sizes.push(short + (i < count ? 0 : 1));
    const blocks = sizes.map(size => Array(size).fill(0));
    let at = 0;
    for (let i = 0; i < short + 1; i++) {
        for (let b = 0; b < spec.blocks; b++) {
            if (i >= sizes[b]) continue;
            let value = 0;
            for (let j = 0; j < 8; j++) value = value * 2 + (bits[at++] ?? 0);
            blocks[b][i] = value;
        }
    }
    const data = [];
    for (const row of blocks) data.push(...row);
    const payload = [];
    for (const value of data) qrBits(payload, value, 8);
    let cursor = 0;
    const take = width => {
        let value = 0;
        for (let i = 0; i < width; i++) value = value * 2 + (payload[cursor++] ?? 0);
        return value;
    };
    if (take(4) !== 4) return '';
    const length = take(spec.v < 10 ? 8 : 16);
    if (length <= 0 || length > 512) return '';
    const bytes = [];
    for (let i = 0; i < length; i++) bytes.push(take(8));
    return new TextDecoder().decode(Uint8Array.from(bytes));
}
