// dbg240.js — HLSMaster 精确复刻诊断
const fs = require('fs');
const { execSync } = require('child_process');
const p = 'engine/zz_dbg240_test.go';
const L = [
  'package engine',
  '',
  'import (',
  '\t"net/http"',
  '\t"net/http/httptest"',
  '\t"testing"',
  '\t"time"',
  ')',
  '',
  'func TestZZDbg240(t *testing.T) {',
  '\tuseTempConfig(t)',
  '\tuseTempDownloadDir(t)',
  '\ths := newHLSServer(3, 256*1024)',
  '\tvar srvURL string',
  '\tsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {',
  '\t\tswitch r.URL.Path {',
  '\t\tcase "/master.m3u8":',
  '\t\t\tw.Write([]byte("#EXTM3U\\n#EXT-X-STREAM-INF:BANDWIDTH=400000\\nlow.m3u8\\n#EXT-X-STREAM-INF:BANDWIDTH=4000000\\nmedia.m3u8\\n"))',
  '\t\tcase "/media.m3u8":',
  '\t\t\tw.Write([]byte(m3u8Body(hs, srvURL)))',
  '\t\tcase "/low.m3u8":',
  '\t\t\tw.Write([]byte("#EXTM3U\\n#EXT-X-ENDLIST\\n"))',
  '\t\tdefault:',
			// seg{N}.ts → 索引 N
			if strings.HasPrefix(r.URL.Path, "/seg") {
				if i, e := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/seg"), ".ts")); e == nil && i >= 0 && i < len(hs.segments) {
					w.Write(hs.encrypt(hs.segments[i], int64(i)))
					return
				}
			}
  '\t\t\thttp.NotFound(w, r)',
  '\t\t}',
  '\t}))',
  '\tdefer srv.Close()',
  '\tsrvURL = srv.URL',
  '\tm, _ := NewManager()',
  '\tpl, perr := m.cl.fetchHLSPlaylist(srvURL + "/master.m3u8")',
  '\tif perr != nil {',
  '\t\tt.Fatalf("解析: %v", perr)',
  '\t}',
  '\tt.Logf("选中流段数=%d seg0=%s", len(pl.Segments), pl.Segments[0].URL)',
  '\tid, err := m.StartHLS(srvURL+"/master.m3u8", "", "", 2, "")',
  '\tif err != nil {',
  '\t\tt.Fatalf("创建: %v", err)',
  '\t}',
  '\tdeadline := time.Now().Add(4 * time.Second)',
  '\tfor time.Now().Before(deadline) {',
  '\t\tfor _, st := range m.States() {',
  '\t\t\tif st.ID == id && (st.Status == "done" || st.Status == "error") {',
  '\t\t\t\tt.Logf("final st=%s err=%q", st.Status, st.Error)',
  '\t\t\t\treturn',
  '\t\t\t}',
  '\t\t}',
  '\t\ttime.Sleep(200 * time.Millisecond)',
  '\t}',
  '}',
].join('\n');
fs.writeFileSync(p, L);
let out;
try {
  out = execSync('go test ./engine/ -run TestZZDbg240 -count=1 -v', { encoding: 'utf8', timeout: 120000 });
} catch (e) {
  out = e.stdout || '';
}
console.log(out.split('\n').filter(l => /选中|final|PASS|FAIL|\.go:[0-9]+:/.test(l)).slice(0, 8).join('\n'));
fs.unlinkSync(p);
console.log('DONE');
