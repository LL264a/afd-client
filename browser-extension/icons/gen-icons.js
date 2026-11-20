/**
 * gen-icons.js —— 一次性图标生成脚本（纯 Node，无依赖）。
 * 生成 icons/icon{16,32,48,128}.png：圆角方块背景（AFD 客户端主色 #5b8cff）+ 白色下载箭头。
 * 运行: node gen-icons.js
 */

'use strict';

const fs = require('fs');
const path = require('path');
const zlib = require('zlib');

/* ---------- PNG 编码 ---------- */

let CRC_TABLE = null;
function crc32(buf) {
  if (!CRC_TABLE) {
    CRC_TABLE = new Int32Array(256);
    for (let n = 0; n < 256; n++) {
      let c = n;
      for (let k = 0; k < 8; k++) c = (c & 1) ? (0xedb88320 ^ (c >>> 1)) : (c >>> 1);
      CRC_TABLE[n] = c;
    }
  }
  let crc = -1;
  for (let i = 0; i < buf.length; i++) crc = (crc >>> 8) ^ CRC_TABLE[(crc ^ buf[i]) & 0xff];
  return (crc ^ -1) >>> 0;
}

function pngChunk(type, data) {
  const len = Buffer.alloc(4);
  len.writeUInt32BE(data.length, 0);
  const body = Buffer.concat([Buffer.from(type, 'ascii'), data]);
  const crc = Buffer.alloc(4);
  crc.writeUInt32BE(crc32(body), 0);
  return Buffer.concat([len, body, crc]);
}

function encodePNG(width, height, rgba) {
  const sig = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8;   // bit depth
  ihdr[9] = 6;   // color type: RGBA
  ihdr[10] = 0;  // compression
  ihdr[11] = 0;  // filter
  ihdr[12] = 0;  // interlace
  const stride = width * 4;
  const raw = Buffer.alloc((stride + 1) * height);
  for (let y = 0; y < height; y++) {
    raw[y * (stride + 1)] = 0; // filter: None
    rgba.copy(raw, y * (stride + 1) + 1, y * stride, (y + 1) * stride);
  }
  const idat = zlib.deflateSync(raw, { level: 9 });
  return Buffer.concat([
    sig,
    pngChunk('IHDR', ihdr),
    pngChunk('IDAT', idat),
    pngChunk('IEND', Buffer.alloc(0))
  ]);
}

/* ---------- 绘制 ---------- */

const BG = [0x5b, 0x8c, 0xff];  // AFD 客户端主色 #5b8cff
const FG = [255, 255, 255];     // 白色箭头

function clamp(v, a, b) { return v < a ? a : (v > b ? b : v); }

/** 圆角方块命中测试（像素坐标）。 */
function inRoundRect(px, py, size, r) {
  const cx = clamp(px, r, size - 1 - r);
  const cy = clamp(py, r, size - 1 - r);
  const dx = px - cx;
  const dy = py - cy;
  return dx * dx + dy * dy <= r * r;
}

/** 下载箭头命中测试（归一化坐标 0..1）：竖杆 + 三角头 + 底部托盘。 */
function inArrow(nx, ny) {
  const shaftHalf = 0.10;
  const headHalf = 0.26;
  const trayHalf = 0.30;
  const yShaftTop = 0.16, yShaftBot = 0.46;
  const yHeadBot = 0.72;
  const yTrayTop = 0.80, yTrayBot = 0.87;

  if (Math.abs(nx - 0.5) <= shaftHalf && ny >= yShaftTop && ny <= yShaftBot) return true;
  if (ny > yShaftBot && ny <= yHeadBot) {
    const t = (ny - yShaftBot) / (yHeadBot - yShaftBot);
    if (Math.abs(nx - 0.5) <= shaftHalf + (headHalf - shaftHalf) * t) return true;
  }
  if (ny >= yTrayTop && ny <= yTrayBot && Math.abs(nx - 0.5) <= trayHalf) return true;
  return false;
}

function drawIcon(size) {
  const r = Math.round(size * 0.22);
  const data = Buffer.alloc(size * size * 4);
  const S = 3; // 3x3 超采样抗锯齿

  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      let cov = 0, fg = 0;
      for (let sy = 0; sy < S; sy++) {
        for (let sx = 0; sx < S; sx++) {
          const px = x + (sx + 0.5) / S;
          const py = y + (sy + 0.5) / S;
          if (inRoundRect(px, py, size, r)) {
            cov++;
            if (inArrow(px / size, py / size)) fg++;
          }
        }
      }
      const c = cov / (S * S);          // 圆角方块覆盖率（= alpha）
      const f = fg / (S * S);           // 箭头覆盖率
      const i = (y * size + x) * 4;
      // out = mix(BG, FG, f) * c
      data[i] = Math.round((BG[0] * (1 - f) + FG[0] * f) * c);
      data[i + 1] = Math.round((BG[1] * (1 - f) + FG[1] * f) * c);
      data[i + 2] = Math.round((BG[2] * (1 - f) + FG[2] * f) * c);
      data[i + 3] = Math.round(c * 255);
    }
  }
  return encodePNG(size, size, data);
}

/* ---------- 生成 ---------- */

const outDir = __dirname;
[16, 32, 48, 128].forEach(function (size) {
  const buf = drawIcon(size);
  const file = path.join(outDir, 'icon' + size + '.png');
  fs.writeFileSync(file, buf);
  console.log('生成 ' + file + ' (' + buf.length + ' bytes)');
});
console.log('完成。');
