/**
 * content.js —— 按需注入的页面采集脚本（chrome.scripting.executeScript, isolated world）。
 * 通过 chrome.scripting 注入后，由 popup 调用 window.__afdCollectPageLinks() 获取结果。
 * 采集: a[href]、source[src]、video[src]、audio[src]；识别疑似媒体（视频/音频/直播流）。
 */

'use strict';

(function installCollector() {
  if (window.__afdCollectorInstalled) return;
  window.__afdCollectorInstalled = true;

  // 疑似媒体的扩展名（视频 / 音频 / 流媒体）
  var MEDIA_EXTS = [
    'mp4', 'm4v', 'webm', 'mkv', 'avi', 'mov', 'flv', 'wmv', 'mpg', 'mpeg',
    'ts', 'm2ts', 'm3u8', 'mpd', 'mp3', 'm4a', 'aac', 'flac', 'wav', 'ogg',
    'opus', 'ape', 'wma'
  ];
  var MEDIA_EXT_SET = new Set(MEDIA_EXTS);
  var OK_PROTOCOLS = new Set(['http:', 'https:', 'ftp:']);

  /** 从路径取小写扩展名（含点），如 ".zip"。 */
  function extFromPath(pathname) {
    var seg = pathname.split('/').pop() || '';
    var m = seg.match(/\.([a-z0-9]{1,8})$/i);
    return m ? ('.' + m[1].toLowerCase()) : '';
  }

  /** 判定是否疑似媒体：扩展名 / 查询串里的流特征 / 元素标签。 */
  function isMediaUrl(urlStr, ext, tag) {
    if (tag === 'video' || tag === 'audio' || tag === 'source') return true;
    if (ext && MEDIA_EXT_SET.has(ext.slice(1))) return true;
    // 查询串特征: .../playlist.m3u8?xxx 或 ?fmt=.mpd 之类的流媒体签名
    if (/\.(m3u8|mpd)([?#]|$)/i.test(urlStr)) return true;
    return false;
  }

  /**
   * 采集本页可下载链接。
   * @returns {{pageUrl: string, pageTitle: string, items: Array<{url: string, name: string, ext: string, isMedia: boolean, tag: string}>}}
   */
  function collectPageLinks() {
    var results = [];
    var seen = new Set();

    function push(raw, tag, nameHint) {
      if (!raw || typeof raw !== 'string') return;
      var s = raw.trim();
      if (!s || s.charAt(0) === '#') return;
      if (/^(javascript|mailto|tel|data|blob|about):/i.test(s)) return;

      var u;
      try { u = new URL(s, location.href); } catch (e) { return; }
      if (!OK_PROTOCOLS.has(u.protocol)) return;

      var href = u.href;
      if (seen.has(href)) return;
      seen.add(href);

      // 纯页面锚点（同页 #xxx）不算下载目标
      if (u.pathname === location.pathname && u.search === location.search && u.hash) return;
      // 指向本页自身
      if (u.href === location.href) return;

      var ext = extFromPath(u.pathname);
      if (!ext) {
        // 流媒体签名可能在查询串里: /play?url=.../x.m3u8
        var qm = href.match(/\.?(m3u8|mpd)(?=[?#&]|$)/i);
        if (qm) ext = '.' + qm[1].toLowerCase();
      }
      var isMedia = isMediaUrl(href, ext, tag);

      // 名称：路径文件名 > 链接文本 > 主机名
      var name = '';
      var seg = u.pathname.split('/').pop() || '';
      try { seg = decodeURIComponent(seg); } catch (e) { /* 保留原样 */ }
      if (seg && seg.indexOf('.') >= 0) {
        name = seg;
      } else if (nameHint) {
        name = String(nameHint).replace(/\s+/g, ' ').trim().slice(0, 80);
      }
      if (!name) name = u.hostname;

      results.push({ url: href, name: name, ext: ext, isMedia: isMedia, tag: tag });
    }

    // <a href>
    var anchors = document.querySelectorAll('a[href]');
    for (var i = 0; i < anchors.length; i++) {
      var a = anchors[i];
      var hint = (a.textContent || a.getAttribute('title') || '').trim();
      push(a.getAttribute('href'), 'a', hint);
    }

    // <video src> / <audio src>
    var mediaEls = document.querySelectorAll('video[src], audio[src]');
    for (var j = 0; j < mediaEls.length; j++) {
      push(mediaEls[j].getAttribute('src'), mediaEls[j].tagName.toLowerCase(), '');
    }

    // <source src>（video/audio/picture 下的源）
    var sources = document.querySelectorAll('source[src]');
    for (var k = 0; k < sources.length; k++) {
      var el = sources[k];
      var parentTag = el.parentElement ? el.parentElement.tagName.toLowerCase() : 'source';
      var tag = (parentTag === 'video' || parentTag === 'audio') ? parentTag : 'source';
      push(el.getAttribute('src'), tag, '');
    }

    return { pageUrl: location.href, pageTitle: document.title || '', items: results };
  }

  window.__afdCollectPageLinks = collectPageLinks;
})();
