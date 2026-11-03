export namespace engine {
	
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
	    truncated: boolean;
	    total: number;
	
	    static createFrom(source: any = {}) {
	        return new LibraryView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.entries = this.convertValues(source["entries"], LibraryEntry);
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
	export class NodeStatView {
	    label: string;
	    bytes: number;
	    segs: number;
	
	    static createFrom(source: any = {}) {
	        return new NodeStatView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.label = source["label"];
	        this.bytes = source["bytes"];
	        this.segs = source["segs"];
	    }
	}
	export class NodeView {
	    name: string;
	    addr: string;
	    status: string;
	    id: string;
	    is_local: boolean;
	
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
	export class SettingsView {
	    download_dir: string;
	    max_concurrent: number;
	    chunk_mb: number;
	
	    static createFrom(source: any = {}) {
	        return new SettingsView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.download_dir = source["download_dir"];
	        this.max_concurrent = source["max_concurrent"];
	        this.chunk_mb = source["chunk_mb"];
	    }
	}
	export class Source {
	    url: string;
	    label: string;
	    cookie: string;
	    token: string;
	    kind: string;
	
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
	    }
	}
	export class SourceHealthView {
	    label: string;
	    bytes: number;
	    segs: number;
	    fails: number;
	    down: boolean;
	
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
	    chunks: ChunkView[];
	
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

}

