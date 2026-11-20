export namespace engine {
	
	export class BatchResult {
	    url: string;
	    id?: string;
	    err?: string;
	
	    static createFrom(source: any = {}) {
	        return new BatchResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.url = source["url"];
	        this.id = source["id"];
	        this.err = source["err"];
	    }
	}
	export class ChunkView {
	    start: number;
	    end: number;
	    done: boolean;
	    by: string;
	
	    static createFrom(source: any = {}) {
	        return new ChunkView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.start = source["start"];
	        this.end = source["end"];
	        this.done = source["done"];
	        this.by = source["by"];
	    }
	}
	export class ClusterStatusView {
	    enabled: boolean;
	    total_nodes: number;
	    online_nodes: number;
	    offline_nodes: number;
	    version?: string;
	    disk_total?: number;
	    disk_free?: number;
	    disk_used?: number;
	    degraded: boolean;
	    degraded_reason?: string;
	
	    static createFrom(source: any = {}) {
	        return new ClusterStatusView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.total_nodes = source["total_nodes"];
	        this.online_nodes = source["online_nodes"];
	        this.offline_nodes = source["offline_nodes"];
	        this.version = source["version"];
	        this.disk_total = source["disk_total"];
	        this.disk_free = source["disk_free"];
	        this.disk_used = source["disk_used"];
	        this.degraded = source["degraded"];
	        this.degraded_reason = source["degraded_reason"];
	    }
	}
	export class FileEntry {
	    name: string;
	    size: number;
	    is_dir: boolean;
	    mod_time: string;
	
	    static createFrom(source: any = {}) {
	        return new FileEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.size = source["size"];
	        this.is_dir = source["is_dir"];
	        this.mod_time = source["mod_time"];
	    }
	}
	export class HistoryEntry {
	    id: string;
	    name: string;
	    path: string;
	    size: number;
	    sha256?: string;
	    verify?: string;
	    elapsed_sec?: number;
	    avg_speed?: number;
	    proto?: string;
	    source_urls?: string[];
	    // Go type: time
	    finished_at: any;
	
	    static createFrom(source: any = {}) {
	        return new HistoryEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.path = source["path"];
	        this.size = source["size"];
	        this.sha256 = source["sha256"];
	        this.verify = source["verify"];
	        this.elapsed_sec = source["elapsed_sec"];
	        this.avg_speed = source["avg_speed"];
	        this.proto = source["proto"];
	        this.source_urls = source["source_urls"];
	        this.finished_at = this.convertValues(source["finished_at"], null);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class LibrarySource {
	    server: string;
	    url: string;
	
	    static createFrom(source: any = {}) {
	        return new LibrarySource(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.server = source["server"];
	        this.url = source["url"];
	    }
	}
	export class LibraryEntry {
	    name: string;
	    path: string;
	    size: number;
	    mod_time: string;
	    is_dir: boolean;
	    sources: LibrarySource[];
	    downloaded: boolean;
	    local_only?: boolean;
	    local_path?: string;
	    task_id?: string;
	    task_status?: string;
	    task_pct?: number;
	
	    static createFrom(source: any = {}) {
	        return new LibraryEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.path = source["path"];
	        this.size = source["size"];
	        this.mod_time = source["mod_time"];
	        this.is_dir = source["is_dir"];
	        this.sources = this.convertValues(source["sources"], LibrarySource);
	        this.downloaded = source["downloaded"];
	        this.local_only = source["local_only"];
	        this.local_path = source["local_path"];
	        this.task_id = source["task_id"];
	        this.task_status = source["task_status"];
	        this.task_pct = source["task_pct"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class LibraryView {
	    path: string;
	    entries: LibraryEntry[];
	    local_entries?: LibraryEntry[];
	    truncated: boolean;
	    total: number;
	
	    static createFrom(source: any = {}) {
	        return new LibraryView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.entries = this.convertValues(source["entries"], LibraryEntry);
	        this.local_entries = this.convertValues(source["local_entries"], LibraryEntry);
	        this.truncated = source["truncated"];
	        this.total = source["total"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class NodeSpeedView {
	    name: string;
	    base: string;
	    self: boolean;
	    mbps: number;
	    err?: string;
	
	    static createFrom(source: any = {}) {
	        return new NodeSpeedView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.base = source["base"];
	        this.self = source["self"];
	        this.mbps = source["mbps"];
	        this.err = source["err"];
	    }
	}
	export class NodeStatView {
	    label: string;
	    host?: string;
	    bytes: number;
	    segs: number;
	    blocked?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new NodeStatView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.label = source["label"];
	        this.host = source["host"];
	        this.bytes = source["bytes"];
	        this.segs = source["segs"];
	        this.blocked = source["blocked"];
	    }
	}
	export class NodeView {
	    name: string;
	    addr: string;
	    status: string;
	    id: string;
	    is_local: boolean;
	    load: number;
	    region?: string;
	    mode?: string;
	    data_dir?: string;
	    disk_total?: number;
	    disk_avail?: number;
	    disk_used?: number;
	    disk_pct?: number;
	    ping_ms?: number;
	    ping_avg?: number;
	
	    static createFrom(source: any = {}) {
	        return new NodeView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.addr = source["addr"];
	        this.status = source["status"];
	        this.id = source["id"];
	        this.is_local = source["is_local"];
	        this.load = source["load"];
	        this.region = source["region"];
	        this.mode = source["mode"];
	        this.data_dir = source["data_dir"];
	        this.disk_total = source["disk_total"];
	        this.disk_avail = source["disk_avail"];
	        this.disk_used = source["disk_used"];
	        this.disk_pct = source["disk_pct"];
	        this.ping_ms = source["ping_ms"];
	        this.ping_avg = source["ping_avg"];
	    }
	}
	export class QueueConf {
	    name: string;
	    max_concurrent?: number;
	
	    static createFrom(source: any = {}) {
	        return new QueueConf(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.max_concurrent = source["max_concurrent"];
	    }
	}
	export class QueueSchedule {
	    name: string;
	    start?: string;
	    stop?: string;
	    enabled: boolean;
	
	    static createFrom(source: any = {}) {
	        return new QueueSchedule(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.start = source["start"];
	        this.stop = source["stop"];
	        this.enabled = source["enabled"];
	    }
	}
	export class ServerCardView {
	    base: string;
	    username: string;
	    nickname?: string;
	    avatar_url?: string;
	    version?: string;
	    ok: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ServerCardView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.base = source["base"];
	        this.username = source["username"];
	        this.nickname = source["nickname"];
	        this.avatar_url = source["avatar_url"];
	        this.version = source["version"];
	        this.ok = source["ok"];
	    }
	}
	export class ServerView {
	    url: string;
	    user: string;
	
	    static createFrom(source: any = {}) {
	        return new ServerView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.url = source["url"];
	        this.user = source["user"];
	    }
	}
	export class SessionView {
	    mode: string;
	    base?: string;
	    user?: string;
	    error?: string;
	    servers?: ServerView[];
	
	    static createFrom(source: any = {}) {
	        return new SessionView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.mode = source["mode"];
	        this.base = source["base"];
	        this.user = source["user"];
	        this.error = source["error"];
	        this.servers = this.convertValues(source["servers"], ServerView);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SiteAuth {
	    host: string;
	    headers: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new SiteAuth(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.host = source["host"];
	        this.headers = source["headers"];
	    }
	}
	export class SettingsView {
	    download_dir: string;
	    max_concurrent: number;
	    chunk_mb: number;
	    pin_entry: boolean;
	    speed_limit_mbps: number;
	    speed_schedule: string;
	    speed_now: number;
	    close_action: string;
	    clipboard_monitor: boolean;
	    after_done: string;
	    theme: string;
	    theme_rgb: string;
	    bg_image: string;
	    bg_dim: number;
	    confirm_download: boolean;
	    conflict_policy: string;
	    auto_retry_max: number;
	    auto_category: boolean;
	    proxy_url: string;
	    queues: QueueConf[];
	    site_auths: SiteAuth[];
	    lib_inline_buttons: string;
	    dblclick_action: string;
	
	    static createFrom(source: any = {}) {
	        return new SettingsView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.download_dir = source["download_dir"];
	        this.max_concurrent = source["max_concurrent"];
	        this.chunk_mb = source["chunk_mb"];
	        this.pin_entry = source["pin_entry"];
	        this.speed_limit_mbps = source["speed_limit_mbps"];
	        this.speed_schedule = source["speed_schedule"];
	        this.speed_now = source["speed_now"];
	        this.close_action = source["close_action"];
	        this.clipboard_monitor = source["clipboard_monitor"];
	        this.after_done = source["after_done"];
	        this.theme = source["theme"];
	        this.theme_rgb = source["theme_rgb"];
	        this.bg_image = source["bg_image"];
	        this.bg_dim = source["bg_dim"];
	        this.confirm_download = source["confirm_download"];
	        this.conflict_policy = source["conflict_policy"];
	        this.auto_retry_max = source["auto_retry_max"];
	        this.auto_category = source["auto_category"];
	        this.proxy_url = source["proxy_url"];
	        this.queues = this.convertValues(source["queues"], QueueConf);
	        this.site_auths = this.convertValues(source["site_auths"], SiteAuth);
	        this.lib_inline_buttons = source["lib_inline_buttons"];
	        this.dblclick_action = source["dblclick_action"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class Source {
	    url: string;
	    label: string;
	    cookie: string;
	    token: string;
	    kind: string;
	    headers?: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new Source(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.url = source["url"];
	        this.label = source["label"];
	        this.cookie = source["cookie"];
	        this.token = source["token"];
	        this.kind = source["kind"];
	        this.headers = source["headers"];
	    }
	}
	export class SourceHealthView {
	    label: string;
	    bytes: number;
	    segs: number;
	    fails: number;
	    down: boolean;
	    speed: number;
	
	    static createFrom(source: any = {}) {
	        return new SourceHealthView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.label = source["label"];
	        this.bytes = source["bytes"];
	        this.segs = source["segs"];
	        this.fails = source["fails"];
	        this.down = source["down"];
	        this.speed = source["speed"];
	    }
	}
	export class TaskActiveView {
	    active: boolean;
	    name: string;
	    id?: string;
	
	    static createFrom(source: any = {}) {
	        return new TaskActiveView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.active = source["active"];
	        this.name = source["name"];
	        this.id = source["id"];
	    }
	}
	export class TaskDetailView {
	    id: string;
	    logs: string[];
	    chunks: ChunkView[];
	
	    static createFrom(source: any = {}) {
	        return new TaskDetailView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.logs = source["logs"];
	        this.chunks = this.convertValues(source["chunks"], ChunkView);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class TaskView {
	    id: string;
	    name: string;
	    proto: string;
	    source: string;
	    path: string;
	    created: string;
	    status: string;
	    error?: string;
	    size: number;
	    done: number;
	    speed: number;
	    conns: number;
	    per_node: NodeStatView[];
	    sources?: string[];
	    health?: SourceHealthView[];
	    sha256?: string;
	    hashing?: boolean;
	    verify?: string;
	    source_urls?: string[];
	    elapsed_sec?: number;
	    avg_speed?: number;
	    queue_pos?: number;
	    retry_in?: number;
	    start_at?: string;
	    queue?: string;
	
	    static createFrom(source: any = {}) {
	        return new TaskView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.proto = source["proto"];
	        this.source = source["source"];
	        this.path = source["path"];
	        this.created = source["created"];
	        this.status = source["status"];
	        this.error = source["error"];
	        this.size = source["size"];
	        this.done = source["done"];
	        this.speed = source["speed"];
	        this.conns = source["conns"];
	        this.per_node = this.convertValues(source["per_node"], NodeStatView);
	        this.sources = source["sources"];
	        this.health = this.convertValues(source["health"], SourceHealthView);
	        this.sha256 = source["sha256"];
	        this.hashing = source["hashing"];
	        this.verify = source["verify"];
	        this.source_urls = source["source_urls"];
	        this.elapsed_sec = source["elapsed_sec"];
	        this.avg_speed = source["avg_speed"];
	        this.queue_pos = source["queue_pos"];
	        this.retry_in = source["retry_in"];
	        this.start_at = source["start_at"];
	        this.queue = source["queue"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class URLProbeView {
	    name: string;
	    size: number;
	    range_ok: boolean;
	    free: number;
	
	    static createFrom(source: any = {}) {
	        return new URLProbeView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.size = source["size"];
	        this.range_ok = source["range_ok"];
	        this.free = source["free"];
	    }
	}
	export class UpdateInfo {
	    latest: string;
	    current: string;
	    asset_url: string;
	    size: number;
	    has_update: boolean;
	    notes?: string;
	
	    static createFrom(source: any = {}) {
	        return new UpdateInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.latest = source["latest"];
	        this.current = source["current"];
	        this.asset_url = source["asset_url"];
	        this.size = source["size"];
	        this.has_update = source["has_update"];
	        this.notes = source["notes"];
	    }
	}
	export class ZipEntry {
	    name: string;
	    size: number;
	
	    static createFrom(source: any = {}) {
	        return new ZipEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.size = source["size"];
	    }
	}

}

