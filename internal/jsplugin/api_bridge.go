package jsplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"songloft/internal/database"
	"songloft/internal/jsruntime"
	"songloft/internal/models"
	"songloft/internal/services"
)

// pluginBootstrapJS 是注入到每个插件 JS 环境的引导代码
// 定义了 songloft 全局对象的基础结构和生命周期回调桩。
//
// 设计原则：所有 __go_bridge 调用统一通过 __callBridge（polyfill 提供）
// 包装为 Promise<string>，songloft.* 接口对外都返回 Promise，
// 调用方必须 `await`。这与 fetch / setTimeout 等 Web 标准 API 行为一致，
// 也是 JS 接口"真异步"的核心契约。
const pluginBootstrapJS = `
// Songloft JS Plugin API 基础框架
var songloft = songloft || {};

// 插件生命周期默认空实现（插件代码通过 globalThis.xxx = ... 覆盖）。
// 注意：必须使用 globalThis 赋值而非 function 声明，
// 否则 QuickJS 中 Annex B 块级函数声明会创建 declarative binding，
// 导致插件 IIFE 中 globalThis.onHTTPRequest = ... 无法覆盖。
//
// onHTTPRequest 默认实现为 async：与异步 songloft.* API 自然组合。
if (typeof globalThis.onInit !== 'function') { globalThis.onInit = async function() {}; }
if (typeof globalThis.onDeinit !== 'function') { globalThis.onDeinit = async function() {}; }
// onQueryBusy 供宿主询问"现在重载你会不会打断正在进行的事"。返回 true（或
// { busy: true, reason: '...' }）时后台自动更新会推迟重载，等空闲了再做。
// 默认 false：不实现这个钩子的插件行为与以前完全一致。
if (typeof globalThis.onQueryBusy !== 'function') { globalThis.onQueryBusy = async function() { return false; }; }
if (typeof globalThis.onHTTPRequest !== 'function') {
    globalThis.onHTTPRequest = async function(req) {
        return { statusCode: 404, headers: {}, body: 'not implemented' };
    };
}
if (typeof globalThis.onWebSocket !== 'function') {
    globalThis.onWebSocket = async function(req, socket) {
        await socket.close(1008, 'onWebSocket not implemented');
    };
}

var __inboundWSRegistry = new Map();

function __inboundWSDataToHex(data) {
    if (typeof data === 'string') {
        return { dataHex: __go_buffer_from(data, 'utf8'), isBinary: false };
    }
    if (data instanceof Uint8Array) {
        var h = '';
        for (var i = 0; i < data.length; i++) h += ('0' + data[i].toString(16)).slice(-2);
        return { dataHex: h, isBinary: true };
    }
    if (data instanceof ArrayBuffer) {
        return __inboundWSDataToHex(new Uint8Array(data));
    }
    if (data && typeof data._hex === 'string') {
        return { dataHex: data._hex, isBinary: true };
    }
    return { dataHex: __go_buffer_from(String(data), 'utf8'), isBinary: false };
}

function __createInboundWebSocket(connId) {
    var socket = {
        id: connId,
        readyState: 1,
        CONNECTING: 0,
        OPEN: 1,
        CLOSING: 2,
        CLOSED: 3,
        onmessage: null,
        onclose: null,
        onerror: null,
        _listeners: { message: [], close: [], error: [] },
        send: function(data) {
            if (this.readyState !== 1) throw new Error('WebSocket is not open');
            var encoded = __inboundWSDataToHex(data);
            return __callBridge('websocket.send', JSON.stringify({
                connId: this.id,
                dataHex: encoded.dataHex,
                isBinary: encoded.isBinary
            }));
        },
        close: function(code, reason) {
            if (this.readyState >= 2) return Promise.resolve();
            this.readyState = 2;
            return __callBridge('websocket.close', JSON.stringify({
                connId: this.id,
                code: code || 1000,
                reason: reason || ''
            }));
        },
        onMessage: function(fn) {
            this.addEventListener('message', fn);
        },
        onClose: function(fn) {
            this.addEventListener('close', fn);
        },
        onError: function(fn) {
            this.addEventListener('error', fn);
        },
        addEventListener: function(type, fn) {
            if (this._listeners[type] && typeof fn === 'function') this._listeners[type].push(fn);
        },
        removeEventListener: function(type, fn) {
            if (!this._listeners[type]) return;
            this._listeners[type] = this._listeners[type].filter(function(f) { return f !== fn; });
        },
        _emit: async function(type, event) {
            event.type = type;
            event.target = this;
            var handler = this['on' + type];
            if (typeof handler === 'function') {
                try { await handler.call(this, event); } catch(e) { console.error('Inbound WebSocket on' + type + ' error:', e); }
            }
            var listeners = this._listeners[type] || [];
            for (var i = 0; i < listeners.length; i++) {
                try { await listeners[i].call(this, event); } catch(e) { console.error('Inbound WebSocket listener error:', e); }
            }
        }
    };
    __inboundWSRegistry.set(connId, socket);
    return socket;
}

async function __handleInboundWebSocketOpen(payload) {
    var socket = __createInboundWebSocket(payload.connId);
    await onWebSocket(payload.request, socket);
}

async function __handleInboundWebSocketMessage(payload) {
    var socket = __inboundWSRegistry.get(payload.connId);
    if (!socket || socket.readyState >= 3) return;
    var data;
    if (payload.isBinary) {
        var h = payload.dataHex || '';
        data = new Uint8Array(h.length / 2);
        for (var i = 0; i < data.length; i++) data[i] = parseInt(h.substr(i * 2, 2), 16);
    } else {
        data = __go_buffer_to_string(payload.dataHex || '', 'utf8');
    }
    await socket._emit('message', { data: data, isBinary: !!payload.isBinary });
}

async function __handleInboundWebSocketClose(payload) {
    var socket = __inboundWSRegistry.get(payload.connId);
    if (!socket) return;
    socket.readyState = 3;
    __inboundWSRegistry.delete(payload.connId);
    await socket._emit('close', {
        code: payload.code || 1000,
        reason: payload.reason || '',
        wasClean: payload.wasClean !== false
    });
}

function __fireAndForgetHostPromise(name, p) {
    Promise.resolve(p).catch(function(e) {
        console.error(name + ' host event error:', (e && e.stack) ? e.stack : e);
    });
}

// 事件订阅（动态注册/取消注册，可在任意时刻调用）
songloft.events = {
    onPlayEvent: function(fn) {
        if (typeof fn === 'function') {
            globalThis.onPlayEvent = fn;
            __callBridge('plugin.registerPlayEvent', '');
        }
    },
    offPlayEvent: function() {
        globalThis.onPlayEvent = undefined;
        __callBridge('plugin.unregisterPlayEvent', '');
    },
    onPlaylistSongsChange: async function(fn) {
        if (typeof fn !== 'function') { throw new TypeError('handler must be a function'); }
        await __callBridge('plugin.registerPlaylistSongsChange', '');
        globalThis.onPlaylistSongsChange = fn;
    },
    offPlaylistSongsChange: async function() {
        await __callBridge('plugin.unregisterPlaylistSongsChange', '');
        globalThis.onPlaylistSongsChange = undefined;
    }
};

// 日志（同步本地操作，无需 await）
songloft.log = {
    info: function(msg) { console.log('[plugin] ' + msg); },
    warn: function(msg) { console.warn('[plugin] ' + msg); },
    error: function(msg) { console.error('[plugin] ' + msg); }
};

// === songloft.storage（async）===
songloft.storage = {
    get: async function(key) {
        var s = await __callBridge('storage.get', key);
        return s ? JSON.parse(s) : null;
    },
    set: async function(key, value) {
        await __callBridge('storage.set', JSON.stringify({key: key, value: value}));
    },
    delete: async function(key) {
        await __callBridge('storage.delete', key);
    },
    keys: async function() {
        var s = await __callBridge('storage.keys', '');
        return s ? JSON.parse(s) : [];
    }
};

// === songloft.persistentStorage（async）===
songloft.persistentStorage = {
    get: async function(key) {
        var s = await __callBridge('persistent-storage.get', key);
        return s ? JSON.parse(s) : null;
    },
    set: async function(key, value) {
        await __callBridge('persistent-storage.set', JSON.stringify({key: key, value: value}));
    },
    delete: async function(key) {
        await __callBridge('persistent-storage.delete', key);
    },
    keys: async function() {
        var s = await __callBridge('persistent-storage.keys', '');
        return s ? JSON.parse(s) : [];
    }
};

// === songloft.songs（async）===
songloft.songs = {
    localLibrary: async function(params) {
        return JSON.parse(await __callBridge('songs.localLibrary', JSON.stringify(params || {})));
    },
    inspectLocalFile: async function(params) {
        return JSON.parse(await __callBridge('songs.inspectLocalFile', JSON.stringify(params)));
    },
    ensureFingerprint: async function(params) {
        return JSON.parse(await __callBridge('songs.ensureFingerprint', JSON.stringify(params)));
    },
    lookupMetadata: async function(params) {
        return JSON.parse(await __callBridge('songs.lookupMetadata', JSON.stringify(params)));
    },
    writeLocalMetadata: async function(params) {
        return JSON.parse(await __callBridge('songs.writeLocalMetadata', JSON.stringify(params)));
    },
    cancelLocalOperation: async function(operationId) {
        await __callBridge('songs.cancelLocalOperation', JSON.stringify({operation_id: operationId}));
    },
    list: async function(options) {
        var s = await __callBridge('songs.list', JSON.stringify(options || {}));
        return s ? JSON.parse(s) : [];
    },
    getById: async function(id) {
        var s = await __callBridge('songs.getById', JSON.stringify({id: id}));
        return s ? JSON.parse(s) : null;
    },
    search: async function(query) {
        var s = await __callBridge('songs.search', JSON.stringify({query: query}));
        return s ? JSON.parse(s) : [];
    },
    download: async function(songId, options) {
        var data = JSON.stringify(Object.assign({song_id: songId}, options || {}));
        var s = await __callBridge('songs.download', data);
        return s ? JSON.parse(s) : null;
    },
    create: async function(songs, options) {
        var s = await __callBridge('songs.create', JSON.stringify({songs: songs || [], probeMetadata: !options || options.probeMetadata !== false}));
        return s ? JSON.parse(s) : [];
    },
    update: async function(id, fields) {
        var data = JSON.stringify(Object.assign({id: id}, fields || {}));
        var s = await __callBridge('songs.update', data);
        return s ? JSON.parse(s) : null;
    },
    delete: async function(id) {
        await __callBridge('songs.delete', JSON.stringify({id: id}));
    },
    setAutoDownload: async function(options) {
        await __callBridge('songs.setAutoDownload', JSON.stringify(options || {}));
    },
    organizePreview: async function(items) {
        var s = await __callBridge('songs.organizePreview', JSON.stringify({items: items || []}));
        return s ? JSON.parse(s) : [];
    },
    organize: async function(items) {
        var s = await __callBridge('songs.organize', JSON.stringify({items: items || []}));
        return s ? JSON.parse(s) : [];
    },
    refreshMetadata: async function(songIds) {
        var s = await __callBridge('songs.refreshMetadata', JSON.stringify({songIds: songIds || []}));
        return s ? JSON.parse(s) : {accepted: 0, skipped: 0};
    }
};

// === songloft.playlists（async）===
songloft.playlists = {
    list: async function() {
        var s = await __callBridge('playlists.list', '');
        return s ? JSON.parse(s) : [];
    },
    getById: async function(id) {
        var s = await __callBridge('playlists.getById', JSON.stringify({id: id}));
        return s ? JSON.parse(s) : null;
    },
    getSongs: async function(id, options) {
        var s = await __callBridge('playlists.getSongs', JSON.stringify({id: id, options: options || {}}));
        return s ? JSON.parse(s) : [];
    },
    search: async function(query, options) {
        var s = await __callBridge('playlists.search', JSON.stringify({query: query, limit: (options && options.limit) || 0, offset: (options && options.offset) || 0}));
        return s ? JSON.parse(s) : [];
    },
    create: async function(playlist) {
        var s = await __callBridge('playlists.create', JSON.stringify(playlist || {}));
        return s ? JSON.parse(s) : null;
    },
    update: async function(id, fields) {
        var data = JSON.stringify(Object.assign({id: id}, fields || {}));
        var s = await __callBridge('playlists.update', data);
        return s ? JSON.parse(s) : null;
    },
    delete: async function(id) {
        await __callBridge('playlists.delete', JSON.stringify({id: id}));
    },
    addSongs: async function(id, songIds) {
        var s = await __callBridge('playlists.addSongs', JSON.stringify({id: id, songIds: songIds || []}));
        return s ? JSON.parse(s) : {added: 0, skipped: 0};
    },
    removeSongs: async function(id, songIds) {
        await __callBridge('playlists.removeSongs', JSON.stringify({id: id, songIds: songIds || []}));
    },
    replaceSongs: async function(id, songIds) {
        if (!Array.isArray(songIds)) throw new Error('songIds must be an array');
        await __callBridge('playlists.replaceSongs', JSON.stringify({id: id, songIds: songIds}));
    },
    reorder: async function(id, songIds) {
        await __callBridge('playlists.reorder', JSON.stringify({id: id, songIds: songIds || []}));
    }
};

// === songloft.tags（async）===
songloft.tags = {
    list: async function(options) {
        var s = await __callBridge('tags.list', JSON.stringify(options || {}));
        return s ? JSON.parse(s) : [];
    },
    getById: async function(id) {
        var s = await __callBridge('tags.getById', JSON.stringify({id: id}));
        return s ? JSON.parse(s) : null;
    },
    create: async function(opts) {
        var s = await __callBridge('tags.create', JSON.stringify(opts || {}));
        return s ? JSON.parse(s) : null;
    },
    update: async function(id, fields) {
        var data = JSON.stringify(Object.assign({id: id}, fields || {}));
        await __callBridge('tags.update', data);
    },
    delete: async function(id) {
        await __callBridge('tags.delete', JSON.stringify({id: id}));
    },
    getSongTags: async function(songId) {
        var s = await __callBridge('tags.getSongTags', JSON.stringify({songId: songId}));
        return s ? JSON.parse(s) : [];
    },
    getPlaylistTags: async function(playlistId) {
        var s = await __callBridge('tags.getPlaylistTags', JSON.stringify({playlistId: playlistId}));
        return s ? JSON.parse(s) : [];
    },
    bindPlaylists: async function(tagId, playlistIds) {
        var s = await __callBridge('tags.bindPlaylists', JSON.stringify({tagId: tagId, playlistIds: playlistIds || []}));
        return s ? JSON.parse(s) : {bound: 0};
    },
    unbindPlaylists: async function(tagId, playlistIds) {
        var s = await __callBridge('tags.unbindPlaylists', JSON.stringify({tagId: tagId, playlistIds: playlistIds || []}));
        return s ? JSON.parse(s) : {unbound: 0};
    },
    bindSongs: async function(tagId, songIds) {
        var s = await __callBridge('tags.bindSongs', JSON.stringify({tagId: tagId, songIds: songIds || []}));
        return s ? JSON.parse(s) : {bound: 0};
    },
    unbindSongs: async function(tagId, songIds) {
        var s = await __callBridge('tags.unbindSongs', JSON.stringify({tagId: tagId, songIds: songIds || []}));
        return s ? JSON.parse(s) : {unbound: 0};
    }
};

// === songloft.plugin（async）===
// 即使 getToken/getHostUrl 内部是 O(1) 的内存读取，也统一返回 Promise，
// 保证 songloft.* API 表面一致；插件代码用 const t = await songloft.plugin.getToken()。
songloft.plugin = {
    getToken: async function() {
        return await __callBridge('plugin.getToken', '');
    },
    getHostUrl: async function() {
        return await __callBridge('plugin.getHostUrl', '');
    },
    getFileUrl: async function(filePath) {
        var r = await __callBridge('plugin.getFileUrl', JSON.stringify({filePath: filePath}));
        return JSON.parse(r).url;
    },
    getNetworkAddresses: async function() {
        var r = await __callBridge('plugin.getNetworkAddresses', '');
        return r ? JSON.parse(r) : [];
    }
};

// === songloft.jsenv（async）===
// 子 JS 环境（独立 QuickJS VM）：用于在插件内创建隔离的 sandbox 跑用户脚本，
// 跨 env 真并行（ExecuteJSParallel），生命周期受 pluginID 管理（DestroyPluginEnvs 自动回收）。
songloft.jsenv = {
    create: async function(name, initCode) {
        var s = await __callBridge('jsenv.create', JSON.stringify({name: name, initCode: initCode || ''}));
        var p = s ? JSON.parse(s) : {};
        if (p.error) throw new Error('jsenv.create: ' + p.error);
        return p.envName;
    },
    execute: async function(name, code, timeoutMs) {
        var s = await __callBridge('jsenv.execute', JSON.stringify({name: name, code: code, timeoutMs: timeoutMs || 30000}));
        return s ? JSON.parse(s) : {result: '', events: []};
    },
    executeWait: async function(name, code, timeoutMs, waitEvents) {
        var s = await __callBridge('jsenv.executeWait', JSON.stringify({name: name, code: code, timeoutMs: timeoutMs || 30000, waitEvents: waitEvents || []}));
        return s ? JSON.parse(s) : {result: '', events: []};
    },
    executeParallel: async function(calls, maxConcurrent) {
        var s = await __callBridge('jsenv.executeParallel', JSON.stringify({calls: calls || [], maxConcurrent: maxConcurrent || 0}));
        return s ? JSON.parse(s) : {successIndex: -1, errors: []};
    },
    destroy: async function(name) {
        await __callBridge('jsenv.destroy', JSON.stringify({name: name}));
    },
    list: async function() {
        var s = await __callBridge('jsenv.list', '');
        return s ? JSON.parse(s) : [];
    }
};

// === songloft.command（async）===
function __songloftBytesToBinary(data) {
    var raw = '';
    for (var i = 0; i < data.length; i += 8192) {
        raw += String.fromCharCode.apply(null, data.subarray(i, Math.min(i + 8192, data.length)));
    }
    return raw;
}

function __songloftBase64ToBytes(encoded) {
    var raw = atob(encoded), bytes = new Uint8Array(raw.length);
    for (var i = 0; i < raw.length; i++) bytes[i] = raw.charCodeAt(i);
    return bytes;
}

songloft.command = {
    exec: async function(program, args, options) {
        var s = await __callBridge('command.exec', JSON.stringify({
            program: program, args: args || [], timeout: (options && options.timeout) || 0,
            stdin: (options && options.stdin) || '', env: (options && options.env) || {}
        }));
        return s ? JSON.parse(s) : {exitCode: -1, stdout: '', stderr: ''};
    },
    start: async function(name, program, args, options) {
        var s = await __callBridge('command.start', JSON.stringify({
            name: name, program: program, args: args || [], env: (options && options.env) || {}
        }));
        return s ? JSON.parse(s) : {};
    },
    spawn: async function(program, args, options) {
        var s = await __callBridge('command.spawn', JSON.stringify({
            program: program, args: args || [], env: (options && options.env) || {}
        }));
        var info = s ? JSON.parse(s) : {};
        var processId = info.processId;
        var closed = false;
        function binaryToBytes(raw) {
            var bytes = new Uint8Array(raw.length);
            for (var i = 0; i < raw.length; i++) bytes[i] = raw.charCodeAt(i);
            return bytes;
        }
        return {
            processId: processId,
            pid: info.pid,
            write: async function(data) {
                if (closed) throw new Error('command stream is closed');
                if (!(data instanceof Uint8Array)) throw new Error('command stream data must be a Uint8Array');
                await __callBridge('command.streamWrite', JSON.stringify({processId: processId, data: btoa(__songloftBytesToBinary(data))}));
            },
            closeStdin: async function() {
                if (closed) return;
                await __callBridge('command.streamCloseStdin', JSON.stringify({processId: processId}));
            },
            readStdout: async function() {
                if (closed) return null;
                var chunk = JSON.parse(await __callBridge('command.streamRead', JSON.stringify({processId: processId})));
                return chunk.done ? null : binaryToBytes(atob(chunk.data));
            },
            wait: async function() {
                return JSON.parse(await __callBridge('command.streamWait', JSON.stringify({processId: processId})));
            },
            stop: async function() {
                if (!closed) await __callBridge('command.streamStop', JSON.stringify({processId: processId}));
            },
            close: async function() {
                if (closed) return;
                closed = true;
                await __callBridge('command.streamClose', JSON.stringify({processId: processId}));
            }
        };
    },
    stop: async function(name) {
        await __callBridge('command.stop', JSON.stringify({name: name}));
    },
    isRunning: async function(name) {
        var s = await __callBridge('command.isRunning', JSON.stringify({name: name}));
        return s === 'true';
    },
    download: async function(url, filename, options) {
        var payload = {url: url, filename: filename};
        if (options) {
            if (options.extract) payload.extract = options.extract;
            if (options.extractTarget) payload.extractTarget = options.extractTarget;
        }
        await __callBridge('command.download', JSON.stringify(payload));
    },
    deleteBin: async function(filename) {
        await __callBridge('command.deleteBin', filename);
    },
    listBin: async function() {
        var s = await __callBridge('command.listBin', '');
        return s ? JSON.parse(s) : [];
    },
    exists: async function(filename) {
        var s = await __callBridge('command.exists', filename);
        return s === 'true';
    }
};
songloft.fs = {
    readFile: async function(path, options) {
        var enc = (options && options.encoding) || 'utf8';
        return await __callBridge('fs.readFile', JSON.stringify({path: path, encoding: enc}));
    },
    writeFile: async function(path, data, options) {
        var enc = (options && options.encoding) || 'utf8';
        await __callBridge('fs.writeFile', JSON.stringify({path: path, data: data, encoding: enc}));
    },
    writeAudioTags: async function(path, tags, options) {
        var request = {path: path, tags: tags, targetPath: options && options.targetPath};
        return JSON.parse(await __callBridge('fs.writeAudioTags', JSON.stringify(request)));
    },
    appendFile: async function(path, data, options) {
        var enc = (options && options.encoding) || 'utf8';
        await __callBridge('fs.appendFile', JSON.stringify({path: path, data: data, encoding: enc}));
    },
    readdir: async function(path) {
        var s = await __callBridge('fs.readdir', JSON.stringify({path: path}));
        return s ? JSON.parse(s) : [];
    },
    unlink: async function(path) {
        await __callBridge('fs.unlink', JSON.stringify({path: path}));
    },
    exists: async function(path) {
        var s = await __callBridge('fs.exists', JSON.stringify({path: path}));
        return s === 'true';
    },
    mkdir: async function(path, options) {
        var recursive = (options && options.recursive) || false;
        await __callBridge('fs.mkdir', JSON.stringify({path: path, recursive: recursive}));
    },
    stat: async function(path) {
        var s = await __callBridge('fs.stat', JSON.stringify({path: path}));
        return JSON.parse(s);
    },
    rename: async function(oldPath, newPath) {
        await __callBridge('fs.rename', JSON.stringify({oldPath: oldPath, newPath: newPath}));
    }
};

// === songloft.lyrics — 歌词提供者注册 ===
songloft.lyrics = {
    registerProvider: function() {
        __callBridge('plugin.registerLyricProvider', '');
    },
    unregisterProvider: function() {
        __callBridge('plugin.unregisterLyricProvider', '');
    }
};

// === songloft.covers — 封面提供者注册 ===
songloft.covers = {
    registerProvider: function() {
        __callBridge('plugin.registerCoverProvider', '');
    },
    unregisterProvider: function() {
        __callBridge('plugin.unregisterCoverProvider', '');
    }
};

songloft.mediaPlayers = {
    registerProvider: function(options) {
        return __callBridge('plugin.registerMediaPlayerProvider', JSON.stringify(options || {}));
    },
    notifyChanged: function(deviceId) {
        return __callBridge('plugin.mediaPlayerChanged', deviceId || '');
    }
};

// === songloft.net — 网络 socket（UDP / TCP）===
songloft.net = {
    // Pull-based HTTP. The handle is available before headers, so cancellation
    // also works during connection setup. Cancellation never waits for a read.
    httpStream: function(url, options) {
        var opts = options || {};
        var cancelled = false, reading = false, done = false;
        var created = __callBridge('net.httpStreamCreate', JSON.stringify({
            url: url, method: opts.method || 'GET', headers: opts.headers || {},
            body: opts.body || '', timeoutMs: opts.timeoutMs || 30000
        })).then(function(s) { return JSON.parse(s); });
        var response = created.then(async function(info) {
            if (cancelled) {
                await __callBridge('net.httpStreamCancel', JSON.stringify({id: info.id}));
                throw new Error('HTTP stream cancelled');
            }
            return JSON.parse(await __callBridge('net.httpStreamHeaders', JSON.stringify({id: info.id})));
        });
        // A caller may cancel without ever awaiting response.
        response.catch(function() {});
        return {
            response: response,
            read: async function() {
                if (cancelled) throw new Error('HTTP stream cancelled');
                if (done) return null;
                if (reading) throw new Error('HTTP stream read already pending');
                reading = true;
                try {
                    await response;
                    var info = await created;
                    if (cancelled) throw new Error('HTTP stream cancelled');
                    var chunk = JSON.parse(await __callBridge('net.httpStreamRead', JSON.stringify({id: info.id})));
                    if (chunk.done) { done = true; return null; }
                    var raw = atob(chunk.data), bytes = new Uint8Array(raw.length);
                    for (var i = 0; i < raw.length; i++) bytes[i] = raw.charCodeAt(i);
                    return bytes;
                } finally { reading = false; }
            },
            cancel: function() {
                cancelled = true;
                return created.then(function(info) {
                    return __callBridge('net.httpStreamCancel', JSON.stringify({id: info.id}));
                }, function() {});
            }
        };
    },
    _handlers: {},      // UDP: socketId -> onData 回调
    _tcpSockets: {},    // TCP: socketId -> socket state
    _tcpListeners: {},  // TCP listenerId -> listener state
    _tcpListenerSeq: 0,
    _httpServers: {},   // HTTP serverId -> server state
    _httpServerSeq: 0,
    udpBind: async function(options) {
        var s = await __callBridge('net.udpBind', JSON.stringify(options || {}));
        return s ? JSON.parse(s) : {};
    },
    // udpSend(socketId, data, addr, interfaceAddress?, options?)
    // options.ttl：IP TTL（0 或省略表示沿用系统默认）。mDNS 建议 255，SSDP 建议 4。
    udpSend: async function(socketId, data, addr, interfaceAddress, options) {
        var opts = options || {};
        await __callBridge('net.udpSend', JSON.stringify({
            socketId: socketId, data: btoa(data), addr: addr,
            interfaceAddress: interfaceAddress || '', ttl: opts.ttl || 0
        }));
    },
    // interfaces() → [{name, index, mtu, up, loopback, multicast, addresses}]
    // 入站监听与组播都需要具体网卡地址：先枚举再选，不要让用户手填。
    interfaces: async function() {
        var s = await __callBridge('net.interfaces', '');
        return s ? JSON.parse(s) : [];
    },
    udpJoinMulticast: async function(socketId, group, interfaceAddress) {
        await __callBridge('net.udpJoinMulticast', JSON.stringify({socketId: socketId, group: group, interfaceAddress: interfaceAddress || ''}));
    },
    udpLeaveMulticast: async function(socketId, group, interfaceAddress) {
        await __callBridge('net.udpLeaveMulticast', JSON.stringify({socketId: socketId, group: group, interfaceAddress: interfaceAddress || ''}));
    },
    udpGetLocalAddr: async function(socketId) {
        var s = await __callBridge('net.udpGetLocalAddr', JSON.stringify({socketId: socketId}));
        return s ? JSON.parse(s) : {};
    },
    udpClose: async function(socketId) {
        await __callBridge('net.udpClose', JSON.stringify({socketId: socketId}));
        delete songloft.net._handlers[socketId];
    },
    onData: function(socketId, handler) {
        songloft.net._handlers[socketId] = handler;
    },
    // tcpConnect(host, port, options?) → { send, onData, onClose, close }
    // 建立出站 TCP 连接（仅允许私有 / 回环地址）。数据接收复用 UDP 的
    // Go readLoop + host event 队列推送模式，通过 __dispatchHostEvent 派发。
    tcpConnect: async function(host, port, options) {
        var opts = options || {};
        var s = await __callBridge('net.tcpConnect', JSON.stringify({
            host: host, port: port, timeout: opts.timeout || 0
        }));
        var info = s ? JSON.parse(s) : {};
        var socketId = info.socketId;
        return songloft.net._makeTCPSocket(info);
    },
    // Bind an IPv4 private, loopback, or link-local address. Accepted sockets
    // are delivered after onConnection is registered and start reading only
    // after the callback has had a chance to attach its handlers.
    tcpListen: async function(address, onConnection) {
        if (typeof onConnection !== 'function') throw new Error('tcpListen requires an onConnection callback');
        var listenerId = 'listener-' + Date.now().toString(16) + '-' + (++songloft.net._tcpListenerSeq).toString(16);
        var state = { _onConnection: onConnection, _onClose: null, _pending: [], _sockets: {}, closed: false };
        songloft.net._tcpListeners[listenerId] = state;
        try {
            var s = await __callBridge('net.tcpListen', JSON.stringify({listenerId: listenerId, address: address}));
            var info = s ? JSON.parse(s) : {};
            return {
                listenerId: listenerId,
                localAddr: info.localAddr,
                onConnection: function(handler) {
                    if (typeof handler !== 'function') throw new Error('onConnection requires a function');
                    state._onConnection = handler;
                    var pending = state._pending.splice(0);
                    for (var i = 0; i < pending.length; i++) songloft.net._deliverTCPConnection(state, pending[i]);
                },
                onClose: function(handler) {
                    state._onClose = handler;
                    if (state.closed && state._closeError) __fireAndForgetHostPromise('tcp_listen_close', handler(state._closeError));
                },
                // 连接配额已满时宿主会拒绝新连接并推 tcp_accept_rejected。
                onConnectionRejected: function(handler) {
                    state._onRejected = handler;
                },
                close: async function() {
                    if (state.closed) return;
                    state.closed = true;
                    delete songloft.net._tcpListeners[listenerId];
                    var sockets = Object.keys(state._sockets);
                    for (var i = 0; i < sockets.length; i++) {
                        var socket = songloft.net._tcpSockets[sockets[i]];
                        if (socket) await socket.handle.close();
                    }
                    await __callBridge('net.tcpListenClose', JSON.stringify({listenerId: listenerId}));
                }
            };
        } catch (error) {
            state.closed = true;
            delete songloft.net._tcpListeners[listenerId];
            throw error;
        }
    },
    // httpServe(address, onRequest?, options?) → HTTP/1.1 服务句柄
    //
    // 宿主负责请求解析、chunked 传输、HEAD（不写 body）、keep-alive 与超时；
    // 插件只需 respond() → write()* → end()。绑定地址限制与 tcpListen 相同。
    httpServe: async function(address, onRequest, options) {
        var opts = options || {};
        var serverId = 'httpserve-' + Date.now().toString(16) + '-' + (++songloft.net._httpServerSeq).toString(16);
        var state = {
            _onRequest: typeof onRequest === 'function' ? onRequest : null,
            _onClose: null, _onRejected: null, _pending: [], _requests: {}, closed: false
        };
        songloft.net._httpServers[serverId] = state;
        try {
            var s = await __callBridge('net.httpServe', JSON.stringify({
                serverId: serverId, address: address,
                maxConnections: opts.maxConnections || 0,
                idleTimeoutMs: opts.idleTimeoutMs || 0,
                writeTimeoutMs: opts.writeTimeoutMs || 0,
                responseTimeoutMs: opts.responseTimeoutMs || 0
            }));
            var info = s ? JSON.parse(s) : {};
            return {
                serverId: serverId,
                localAddr: info.localAddr,
                onRequest: function(handler) {
                    if (typeof handler !== 'function') throw new Error('onRequest requires a function');
                    state._onRequest = handler;
                    var pending = state._pending.splice(0);
                    for (var i = 0; i < pending.length; i++) songloft.net._deliverHTTPRequest(state, pending[i]);
                },
                onClose: function(handler) { state._onClose = handler; },
                onConnectionRejected: function(handler) { state._onRejected = handler; },
                close: async function() {
                    if (state.closed) return;
                    state.closed = true;
                    delete songloft.net._httpServers[serverId];
                    var ids = Object.keys(state._requests);
                    for (var i = 0; i < ids.length; i++) {
                        var req = state._requests[ids[i]];
                        if (req) req._finish();
                    }
                    state._requests = {};
                    await __callBridge('net.httpServeClose', JSON.stringify({serverId: serverId}));
                }
            };
        } catch (error) {
            state.closed = true;
            delete songloft.net._httpServers[serverId];
            throw error;
        }
    }
};

songloft.net._makeTCPSocket = function(info, listenerState) {
    var socketId = info.socketId;
    var state = { _dataHandler: null, _closeHandler: null, _closeError: '', closed: false, listenerState: listenerState || null };
    var handle = {
        socketId: socketId,
        localAddr: info.localAddr,
        remoteAddr: info.remoteAddr,
        send: async function(data, options) {
            if (state.closed) throw new Error('TCP socket is closed');
            var opts = options || {};
            var payload;
            if (opts.base64) {
                // 已是 base64（通常是 onData / transcode.read 拿到的）：跳过 btoa，
                // 多音箱 fanout 复用同一份编码结果。
                if (typeof data !== 'string') throw new Error('TCP base64 data must be a string');
                payload = data;
            } else {
                if (typeof data !== 'string' && !(data instanceof Uint8Array)) throw new Error('TCP data must be a string or Uint8Array');
                payload = btoa(data instanceof Uint8Array ? __songloftBytesToBinary(data) : data);
            }
            // options.writeTimeoutMs：慢客户端超时（毫秒，0 = 不超时）。
            // fanout 场景必须能放弃卡住的客户端，否则一个慢音箱会拖住整条流。
            await __callBridge('net.tcpSend', JSON.stringify({
                socketId: socketId, data: payload, writeTimeout: opts.writeTimeoutMs || 0
            }));
        },
        onData: function(handler) {
            state._dataHandler = handler;
            // 出站连接由插件显式开始读：connect 到 onData 之间隔着一次 bridge 往返，
            // 宿主抢跑会丢掉这段时间到达的数据。入站连接由宿主在交付后启动。
            if (!state.listenerState && !state._readStarted) {
                state._readStarted = true;
                __callBridge('net.tcpStartRead', JSON.stringify({socketId: socketId})).catch(function(error) {
                    console.error('TCP onData start failed:', error);
                });
            }
        },
        onClose: function(handler) { state._closeHandler = handler; },
        close: async function() {
            if (state.closed) return;
            state.closed = true;
            delete songloft.net._tcpSockets[socketId];
            if (state.listenerState) delete state.listenerState._sockets[socketId];
            await __callBridge('net.tcpClose', JSON.stringify({socketId: socketId}));
        }
    };
    state.handle = handle;
    songloft.net._tcpSockets[socketId] = state;
    if (listenerState) listenerState._sockets[socketId] = true;
    return handle;
};

songloft.net._deliverTCPConnection = function(listenerState, info) {
    var socket = songloft.net._makeTCPSocket(info, listenerState);
    try {
        var result = listenerState._onConnection(socket);
        __callBridge('net.tcpStartRead', JSON.stringify({socketId: socket.socketId})).catch(function(error) {
            console.error('TCP accepted socket start failed:', error);
        });
        __fireAndForgetHostPromise('tcp_accept', result);
    } catch (error) {
        void socket.close();
        console.error('TCP accept callback failed:', error);
    }
};

songloft.net._makeHTTPRequest = function(serverState, info) {
    var requestId = info.requestId;
    var responded = false, finished = false;
    var request = {
        requestId: requestId,
        method: info.method,
        path: info.path,
        query: info.query || '',
        headers: info.headers || {},
        remoteAddr: info.remoteAddr,
        body: info.body ? __songloftBase64ToBytes(info.body) : null,
        // respond({status, headers}) 写响应头，只能调用一次。
        respond: async function(response) {
            if (finished) throw new Error('HTTP request already finished');
            if (responded) throw new Error('HTTP response headers already sent');
            var res = response || {};
            await __callBridge('net.httpServeRespond', JSON.stringify({
                requestId: requestId, status: res.status || 200, headers: res.headers || {}
            }));
            responded = true;
        },
        // write(Uint8Array|string, options?)：单块 ≤ 64 KiB，队列满时等待（背压）。
        write: async function(data, options) {
            if (finished) throw new Error('HTTP request already finished');
            if (!responded) throw new Error('respond() must be called before write()');
            var opts = options || {};
            var payload;
            if (opts.base64) {
                // transcode.read({base64: true}) 的输出可直接转发，零编解码。
                if (typeof data !== 'string') throw new Error('HTTP base64 data must be a string');
                payload = data;
            } else {
                if (typeof data === 'string') {
                    payload = btoa(data);
                } else if (data instanceof Uint8Array) {
                    payload = btoa(__songloftBytesToBinary(data));
                } else {
                    throw new Error('HTTP data must be a string or Uint8Array');
                }
            }
            await __callBridge('net.httpServeWrite', JSON.stringify({requestId: requestId, data: payload}));
        },
        end: async function() {
            if (finished) return;
            finished = true;
            delete serverState._requests[requestId];
            await __callBridge('net.httpServeEnd', JSON.stringify({requestId: requestId}));
        },
        abort: async function() {
            if (finished) return;
            finished = true;
            delete serverState._requests[requestId];
            await __callBridge('net.httpServeAbort', JSON.stringify({requestId: requestId}));
        },
        _finish: function() {
            finished = true;
            delete serverState._requests[requestId];
        }
    };
    serverState._requests[requestId] = request;
    return request;
};

songloft.net._deliverHTTPRequest = function(serverState, info) {
    var request = songloft.net._makeHTTPRequest(serverState, info);
    try {
        __fireAndForgetHostPromise('http_request', serverState._onRequest(request));
    } catch (error) {
        console.error('HTTP request callback failed:', error);
        request.abort();
    }
};

// === songloft.transcode — 宿主管理的流式音频转码 ===
//
// 输入 / 输出格式都是宿主白名单，插件拿不到任意 FFmpeg 参数：
//   input.format: auto | mpegts | adts | mp3 | wav | flac | ogg
//   input.codec : （可选）aac | mp3 | opus | flac | pcm_s16le | pcm_s24le
//   output.preset: mp3-128k | mp3-192k | mp3-320k
songloft.transcode = {
    openStream: async function(options) {
        var opts = options || {};
        var input = opts.input || {};
        var output = opts.output || {};
        var s = await __callBridge('transcode.open', JSON.stringify({
            input: {format: input.format || 'auto', codec: input.codec || ''},
            output: {preset: output.preset || ''}
        }));
        var info = s ? JSON.parse(s) : {};
        var streamId = info.streamId;
        var closed = false;
        return {
            streamId: streamId,
            presets: info.presets || [],
            // write(Uint8Array|string, options?)：单块 ≤ 64 KiB；FFmpeg 消费不过来时阻塞（背压）。
            // options.base64 为 true 时直接传 base64 字符串（TCP onData 的数据可原样转发）。
            write: async function(data, options) {
                if (closed) throw new Error('transcode stream is closed');
                var writeOpts = options || {};
                var payload;
                if (writeOpts.base64) {
                    if (typeof data !== 'string') throw new Error('transcode base64 input must be a string');
                    payload = data;
                } else {
                    if (!(data instanceof Uint8Array)) throw new Error('transcode input must be a Uint8Array');
                    payload = btoa(__songloftBytesToBinary(data));
                }
                await __callBridge('transcode.write', JSON.stringify({
                    streamId: streamId, data: payload
                }));
            },
            // read(options?) → Uint8Array；输出已 flush 完时返回 null。
            // options.base64 为 true 时直接返回 base64 字符串，可原样转发给 HTTP / TCP 写调用。
            read: async function(options) {
                if (closed) throw new Error('transcode stream is closed');
                var readOpts = options || {};
                var chunk = JSON.parse(await __callBridge('transcode.read', JSON.stringify({streamId: streamId})));
                if (chunk.done) return null;
                return readOpts.base64 ? chunk.data : __songloftBase64ToBytes(chunk.data);
            },
            // closeInput()：声明输入 EOF，之后继续 read() 直到 null。
            closeInput: async function() {
                if (closed) throw new Error('transcode stream is closed');
                await __callBridge('transcode.closeInput', JSON.stringify({streamId: streamId}));
            },
            // result() → {exitCode, stderr, error}；必须在 cancel() 之前调用。
            result: async function() {
                if (closed) throw new Error('transcode stream is closed');
                return JSON.parse(await __callBridge('transcode.result', JSON.stringify({streamId: streamId})));
            },
            // cancel()：立即终止 FFmpeg 并释放预算。幂等。
            cancel: async function() {
                if (closed) return;
                closed = true;
                await __callBridge('transcode.cancel', JSON.stringify({streamId: streamId}));
            }
        };
    }
};

// 事件分发 dispatcher：Go 侧通过 vm.CallValue("__dispatchXxx", jsonStr) 调用，
// jsonStr 作为原生 JS 字符串传入（不经源码 parse），dispatcher 内用原生 JSON.parse。
// 替代以前每个事件都把 JSON 内联进源码字符串再让引擎 parse/compile 的开销。
globalThis.__dispatchPlayEvent = async function(s) {
    if (typeof onPlayEvent === 'function') { await onPlayEvent(JSON.parse(s)); }
};
globalThis.__dispatchPlaylistSongsChange = async function(s) {
    if (typeof onPlaylistSongsChange === 'function') { await onPlaylistSongsChange(JSON.parse(s)); }
};
globalThis.__dispatchNetData = async function(socketId, s) {
    var h = songloft.net._handlers[socketId];
    if (typeof h === 'function') { await h(JSON.parse(s)); }
};
// === router 流式响应（req.createStream）===
// 宿主在 handler 返回后保留 ResponseWriter，插件在别处（转码读循环、TCP 回调）继续写。
// handler 必须立即返回句柄：否则会占住插件唯一的 worker，并被 scheduler 的调用超时掐断。
globalThis.__songloftResponseStreams = {};
globalThis.__songloftCreateResponseStream = function(requestId, options) {
    var opts = options || {};
    var state = { _closeHandler: null };
    var opened = __callBridge('response.streamOpen', JSON.stringify({
        requestId: requestId, writeTimeoutMs: opts.writeTimeoutMs || 0
    }));
    // 开流失败（配额已满 / 桥接已关闭）时插件可能直接 return 句柄而不 await 任何方法，
    // 没有 catch 的 rejection 会被 QuickJS 静默丢弃；留一条日志便于定位。
    opened.catch(function(e) {
        console.error('response.streamOpen failed: ' + (e && e.message ? e.message : e));
    });
    var handle = {
        // 供宿主识别为流式响应（JSON.stringify 只保留数据属性，函数被丢弃）
        stream: { streamId: requestId },
        streamId: requestId,
        respond: async function(response) {
            var r = response || {};
            await opened;
            await __callBridge('response.streamRespond', JSON.stringify({
                requestId: requestId, status: r.status || 200, headers: r.headers || {}
            }));
        },
        write: async function(data, options) {
            var o = options || {};
            var payload;
            if (o.base64) {
                // transcode.read({base64: true}) 的输出可直接转发，零编解码。
                if (typeof data !== 'string') throw new Error('HTTP base64 data must be a string');
                payload = data;
            } else {
                if (typeof data === 'string') {
                    payload = btoa(data);
                } else if (data instanceof Uint8Array) {
                    payload = btoa(__songloftBytesToBinary(data));
                } else {
                    throw new Error('HTTP data must be a string or Uint8Array');
                }
            }
            await opened;
            await __callBridge('response.streamWrite', JSON.stringify({requestId: requestId, data: payload}));
        },
        // 一次 bridge 往返把同一份数据写给多条流（多音箱 fanout）：宿主只解码一次
        // base64，然后并发写各路。逐路 write 会把 bridge 往返、JSON 拷贝和 base64
        // 解码都乘以 N（实测 8 路 576 B 帧：330 次/s 往返）。
        // 返回 { written, failed }：某一路写失败（客户端断开 / 写超时）只结束那一路
        // 并推 onClose，其他路不受影响。
        broadcast: async function(streams, data, options) {
            var o = options || {};
            var list = Array.isArray(streams) ? streams : (streams ? [streams] : []);
            var ids = [];
            for (var i = 0; i < list.length; i++) {
                var target = list[i];
                if (!target) continue;
                var id = target.streamId || (target.stream && target.stream.streamId);
                if (!id) throw new Error('HTTP broadcast: invalid stream handle');
                if (ids.indexOf(id) === -1) ids.push(id);
            }
            if (ids.length === 0) throw new Error('HTTP broadcast: no target streams');
            var payload;
            if (o.base64) {
                if (typeof data !== 'string') throw new Error('HTTP base64 data must be a string');
                payload = data;
            } else if (typeof data === 'string') {
                payload = btoa(data);
            } else if (data instanceof Uint8Array) {
                payload = btoa(__songloftBytesToBinary(data));
            } else {
                throw new Error('HTTP data must be a string or Uint8Array');
            }
            await opened;
            // __callBridge resolve 的是宿主返回的原始 JSON 字符串；解析成对象再给插件，
            // 与 songloft.* 其他 API 的返回值形态保持一致。
            var raw = await __callBridge('response.streamBroadcast', JSON.stringify({
                requestIds: ids, data: payload
            }));
            return JSON.parse(raw);
        },
        end: async function() {
            await opened;
            await __callBridge('response.streamEnd', JSON.stringify({requestId: requestId}));
            delete globalThis.__songloftResponseStreams[requestId];
        },
        abort: async function() {
            await opened;
            await __callBridge('response.streamAbort', JSON.stringify({requestId: requestId}));
            delete globalThis.__songloftResponseStreams[requestId];
        },
        onClose: function(handler) { state._closeHandler = handler; }
    };
    globalThis.__songloftResponseStreams[requestId] = state;
    return handle;
};

// 由 polyfill 的 __dispatchHTTP / __dispatchHTTPB64 在调用 onHTTPRequest 之前调用。
// 只有路由层预分配了 requestId 的请求才有 createStream（InvokeHTTP 直调没有）。
globalThis.__songloftPrepareHTTPRequest = function(req) {
    if (!req || !req.requestId) return;
    req.createStream = function(options) {
        return globalThis.__songloftCreateResponseStream(req.requestId, options);
    };
};

globalThis.__dispatchHostEvent = function(type, id, s) {
    try {
        if (type === 'net_data') {
            var h = songloft.net._handlers[id];
            if (typeof h === 'function') { __fireAndForgetHostPromise('net_data', h(JSON.parse(s))); }
            return;
        }
        if (type === 'tcp_data') {
            var ts = songloft.net._tcpSockets[id];
            if (ts && typeof ts._dataHandler === 'function') {
                __fireAndForgetHostPromise('tcp_data', ts._dataHandler(JSON.parse(s).data));
            }
            return;
        }
        if (type === 'tcp_close') {
            var tc = songloft.net._tcpSockets[id];
            if (tc) {
                delete songloft.net._tcpSockets[id];
                tc.closed = true;
                if (tc.listenerState) delete tc.listenerState._sockets[id];
                if (typeof tc._closeHandler === 'function') {
                    // 传入 {socketId, dropped}；旧插件忽略参数即可。
                    __fireAndForgetHostPromise('tcp_close', tc._closeHandler(JSON.parse(s)));
                }
            }
            return;
        }
        if (type === 'tcp_accept') {
            var listener = songloft.net._tcpListeners[id];
            var info = JSON.parse(s);
            if (!listener || listener.closed) {
                __callBridge('net.tcpClose', JSON.stringify({socketId: info.socketId})).catch(function() {});
                return;
            }
            if (typeof listener._onConnection === 'function') {
                songloft.net._deliverTCPConnection(listener, info);
            } else {
                listener._pending.push(info);
            }
            return;
        }
        if (type === 'tcp_listen_close') {
            var closedListener = songloft.net._tcpListeners[id];
            if (closedListener) {
                closedListener.closed = true;
                closedListener._closeError = JSON.parse(s).error || 'TCP listener closed';
                delete songloft.net._tcpListeners[id];
                var socketIds = Object.keys(closedListener._sockets);
                for (var i = 0; i < socketIds.length; i++) {
                    var socketState = songloft.net._tcpSockets[socketIds[i]];
                    if (socketState) {
                        socketState.closed = true;
                        delete songloft.net._tcpSockets[socketIds[i]];
                        if (typeof socketState._closeHandler === 'function') __fireAndForgetHostPromise('tcp_close', socketState._closeHandler());
                    }
                }
                if (typeof closedListener._onClose === 'function') __fireAndForgetHostPromise('tcp_listen_close', closedListener._onClose(closedListener._closeError));
            }
            return;
        }
        if (type === 'tcp_accept_rejected') {
            var rejectedListener = songloft.net._tcpListeners[id];
            if (rejectedListener && typeof rejectedListener._onRejected === 'function') {
                __fireAndForgetHostPromise('tcp_accept_rejected', rejectedListener._onRejected(JSON.parse(s)));
            }
            return;
        }
        if (type === 'http_request') {
            var httpServer = songloft.net._httpServers[id];
            var requestInfo = JSON.parse(s);
            if (!httpServer || httpServer.closed) {
                __callBridge('net.httpServeAbort', JSON.stringify({requestId: requestInfo.requestId})).catch(function() {});
                return;
            }
            if (typeof httpServer._onRequest === 'function') {
                songloft.net._deliverHTTPRequest(httpServer, requestInfo);
            } else {
                httpServer._pending.push(requestInfo);
            }
            return;
        }
        if (type === 'http_serve_close') {
            var closedServer = songloft.net._httpServers[id];
            if (closedServer) {
                closedServer.closed = true;
                delete songloft.net._httpServers[id];
                var pendingIds = Object.keys(closedServer._requests);
                for (var i = 0; i < pendingIds.length; i++) closedServer._requests[pendingIds[i]]._finish();
                closedServer._requests = {};
                if (typeof closedServer._onClose === 'function') {
                    __fireAndForgetHostPromise('http_serve_close', closedServer._onClose(JSON.parse(s).error || 'HTTP server closed'));
                }
            }
            return;
        }
        if (type === 'http_conn_rejected') {
            var rejectServer = songloft.net._httpServers[id];
            if (rejectServer && typeof rejectServer._onRejected === 'function') {
                __fireAndForgetHostPromise('http_conn_rejected', rejectServer._onRejected(JSON.parse(s)));
            }
            return;
        }
        if (type === 'response_stream_close') {
            var closedRespStream = globalThis.__songloftResponseStreams[id];
            if (closedRespStream) {
                delete globalThis.__songloftResponseStreams[id];
                if (typeof closedRespStream._closeHandler === 'function') {
                    __fireAndForgetHostPromise('response_stream_close', closedRespStream._closeHandler(JSON.parse(s)));
                }
            }
            return;
        }
        if (type === 'inbound_ws_message') {
            __fireAndForgetHostPromise('inbound_ws_message', __handleInboundWebSocketMessage(JSON.parse(s)));
            return;
        }
        if (type === 'inbound_ws_close') {
            __fireAndForgetHostPromise('inbound_ws_close', __handleInboundWebSocketClose(JSON.parse(s)));
            return;
        }
        console.warn('unknown host event type: ' + type);
    } catch(e) {
        console.error(type + ' host event dispatch error:', (e && e.stack) ? e.stack : e);
    }
};
globalThis.__dispatchWSOpen = async function(s) {
    await __handleInboundWebSocketOpen(JSON.parse(s));
};
globalThis.__dispatchWSMessage = async function(s) {
    await __handleInboundWebSocketMessage(JSON.parse(s));
};
globalThis.__dispatchWSClose = async function(s) {
    await __handleInboundWebSocketClose(JSON.parse(s));
};
`

// GetBootstrapCode 返回插件引导 JS 代码（含通信 API）
func GetBootstrapCode() string {
	return pluginBootstrapJS + GenerateCommJS()
}

// BridgeHandler 处理 JS 通过 __go_bridge 调用的请求
type BridgeHandler struct {
	service               *JSService
	permissions           []string
	dataDir               string                   // data/jsplugins_data/
	db                    database.DB              // 数据库访问（用于 songs/playlists 查询）
	songDownloader        *services.SongDownloader // 歌曲下载服务（songs.download bridge 调用）
	songService           *services.SongService    // 歌曲服务（songs.create/update/delete）
	localMu               sync.Mutex
	localOperations       map[string]context.CancelFunc
	localClosed           bool
	lookupLyrics          func(context.Context, string, string, string, float64, string, string) (*models.LyricPayload, error)
	lookupCover           func(context.Context, string, string, string, string, string) (string, error)
	playlistService       *services.PlaylistService   // 歌单服务（playlists 写操作）
	songTagService        *services.SongTagService    // 标签服务（tags.* bridge 调用）
	metadataRefresher     *services.MetadataRefresher // 元数据刷新服务（songs.refreshMetadata bridge 调用）
	pluginToken           string                      // 插件专用的永久 JWT Token
	port                  string                      // 服务器监听端口（用于构造宿主 URL）
	basePath              string                      // 宿主部署路径，由 Manager 在创建时传入
	portMu                sync.RWMutex
	processes             sync.Map // map[name]*managedProcess — 后台进程跟踪
	streamProcesses       sync.Map // map[processID]*managedStreamProcess — 有界标准流进程
	processQuotaMu        sync.Mutex
	streamProcessMu       sync.Mutex
	streamProcessSeq      atomic.Uint64
	streamProcessesClosed bool
	streamInflight        atomic.Int32 // command.streamRead / streamWait 的在飞调用数
	udpSockets            sync.Map     // map[socketID]*managedUDPSocket — UDP socket 跟踪
	tcpSockets            sync.Map     // map[socketID]*managedTCPSocket — TCP 连接跟踪
	tcpListeners          sync.Map     // map[listenerID]*managedTCPListener — 入站 TCP listener 跟踪
	udpQuotaMu            sync.Mutex   // 保护 UDP 配额检查到 socket 注册之间的原子性
	udpClosed             bool
	tcpQuotaMu            sync.Mutex // 同时登记拨号中和已连接的 TCP socket
	tcpDials              map[uint64]context.CancelFunc
	tcpClosed             bool
	socketIDSeq           atomic.Uint64 // UDP/TCP socket ID 共享的递增序号
	httpMu                sync.Mutex
	httpStreams           map[string]*managedHTTPStream
	httpClosed            bool
	httpServers           sync.Map      // map[serverID]*managedHTTPServer — 入站 HTTP 服务（独立端口）
	httpRequests          sync.Map      // map[requestID]*managedHTTPResponse — 待 JS 响应的请求
	httpServerMu          sync.Mutex    // 保护 server 配额检查到注册之间的 原子性
	httpServerSeq         atomic.Uint64 // HTTP 服务 ID 递增序号
	httpServersClosed     bool
	responseStreams       sync.Map      // map[requestID]*managedResponseStream — router 流式响应
	responseStreamMu      sync.Mutex    // 保护配额检查到 open 之间的原子性
	responseStreamSeq     atomic.Uint64 // 请求级流 ID 递增序号
	responseStreamsClosed bool
	activeResponseStreams atomic.Int32 // 已 open 的流数（配额占用）
	// responseStreamRespondTimeout 允许测试注入 respond 兜底超时；0 表示用默认常量。
	responseStreamRespondTimeout time.Duration
	cacheService                 *services.CacheService // 宿主转码（transcode.*）的 FFmpeg 与预算来源
	transcodeStreams             sync.Map               // map[streamID]*managedTranscodeStream
	transcodeMu                  sync.Mutex
	transcodeSeq                 atomic.Uint64
	transcodeClosed              bool
	transcodeInflight            atomic.Int32 // transcode.read 的在飞调用数
	// eventPoster 允许测试注入事件投递实现；nil 时走 postHostEvent。
	eventPoster                     func(eventType, id, data string) error
	eventStallTimeout               time.Duration // 测试可注入的背压预算覆盖；0 表示用默认常量
	inboundWebSockets               sync.Map      // map[connID]*managedInboundWebSocket — 入站 WebSocket 连接
	inboundWebSocketIDSeq           atomic.Uint64 // 入站 WebSocket 连接 ID 递增序号
	onPlaylistSongsChangeRegister   func(entryPath string)
	onPlaylistSongsChangeUnregister func(entryPath string)
	onPlayEventRegister             func(entryPath string) // 播放事件订阅回调
	onPlayEventUnregister           func(entryPath string) // 播放事件取消订阅回调
	onLyricProviderRegister         func(entryPath string) // 歌词提供者注册回调
	onLyricProviderUnregister       func(entryPath string) // 歌词提供者取消注册回调
	onCoverProviderRegister         func(entryPath string) // 封面提供者注册回调
	onMediaPlayerProviderRegister   func(entryPath string, version int)
	onMediaPlayerChange             func(entryPath string)
	onCoverProviderUnregister       func(entryPath string) // 封面提供者取消注册回调
}

func (h *BridgeHandler) setPort(port string) {
	h.portMu.Lock()
	h.port = port
	h.portMu.Unlock()
}

func (h *BridgeHandler) hostPort() string {
	h.portMu.RLock()
	port := h.port
	h.portMu.RUnlock()
	if port == "" {
		return "58091"
	}
	return port
}

// NewBridgeHandler 创建桥接处理器
func NewBridgeHandler(service *JSService, dataDir string, db database.DB, songDownloader *services.SongDownloader, songService *services.SongService, playlistService *services.PlaylistService, songTagService *services.SongTagService, metadataRefresher *services.MetadataRefresher, pluginToken, port, basePath string) *BridgeHandler {
	return &BridgeHandler{
		service:           service,
		permissions:       service.plugin.Permissions,
		dataDir:           dataDir,
		db:                db,
		songDownloader:    songDownloader,
		songService:       songService,
		playlistService:   playlistService,
		songTagService:    songTagService,
		metadataRefresher: metadataRefresher,
		pluginToken:       pluginToken,
		port:              port,
		basePath:          basePath,
	}
}

func (h *BridgeHandler) postHostEvent(eventType, id, data string) error {
	if h == nil || h.service == nil || h.service.jsManager == nil {
		return fmt.Errorf("host event runtime unavailable")
	}
	envID := h.service.EnvID()
	if envID == "" {
		return fmt.Errorf("host event env unavailable")
	}
	return h.service.jsManager.PostHostEvent(envID, eventType, id, data)
}

// deliverHostEvent 是所有读循环 / 监听循环投递事件的统一入口。
// 测试可注入 eventPoster 模拟「事件队列已满」等宿主侧条件。
func (h *BridgeHandler) deliverHostEvent(eventType, id, data string) error {
	if h.eventPoster != nil {
		return h.eventPoster(eventType, id, data)
	}
	return h.postHostEvent(eventType, id, data)
}

// SetCacheService 注入缓存服务，供 transcode.* 复用宿主 FFmpeg 路径与转码预算。
func (h *BridgeHandler) SetCacheService(cacheService *services.CacheService) {
	h.cacheService = cacheService
}

// HandleBridgeCall 处理桥接调用（由 jsruntime 层回调）
// action: 如 "http.get", "storage.set" 等
// data: JSON 参数
func (h *BridgeHandler) HandleBridgeCall(action, data string) (string, error) {
	// plugin.* 操作是插件内置能力，不需要额外权限声明
	if strings.HasPrefix(action, "plugin.") {
		return h.handlePlugin(action, data)
	}

	// response.* 是插件 HTTP 路由的流式响应形态：不新开端口、不访问网络，只能作用于
	// 插件自己的请求，权限模型与普通插件路由一致（是否对局域网暴露由 manifest 的
	// publicPaths 决定），因此不需要额外权限。
	if strings.HasPrefix(action, "response.") {
		return h.handleResponseStream(action, data)
	}

	// fs.* 操作的权限按路径类型在 resolveFSPath 内细粒度检查，跳过通用检查
	if !strings.HasPrefix(action, "fs.") {
		requiredPerm := extractPermFromAction(action)
		if !CheckPermission(h.permissions, requiredPerm) {
			return "", fmt.Errorf("permission denied: requires '%s'", requiredPerm)
		}
	}

	// 分发到具体处理器
	switch {
	case strings.HasPrefix(action, "persistent-storage."):
		return h.handlePersistentStorage(action, data)
	case strings.HasPrefix(action, "storage."):
		return h.handleStorage(action, data)
	case strings.HasPrefix(action, "songs."):
		return h.handleSongs(action, data)
	case strings.HasPrefix(action, "playlists."):
		return h.handlePlaylists(action, data)
	case strings.HasPrefix(action, "tags."):
		return h.handleTags(action, data)
	case strings.HasPrefix(action, "comm."):
		return h.handleComm(action, data)
	case strings.HasPrefix(action, "jsenv."):
		return h.handleJSEnv(action, data)
	case strings.HasPrefix(action, "command."):
		return h.handleCommand(action, data)
	case strings.HasPrefix(action, "fs."):
		return h.handleFS(action, data)
	case strings.HasPrefix(action, "net."):
		return h.handleNet(action, data)
	case strings.HasPrefix(action, "transcode."):
		return h.handleTranscode(action, data)
	case strings.HasPrefix(action, "websocket."):
		return h.handleWebSocket(action, data)
	default:
		return "", fmt.Errorf("unknown action: %s", action)
	}
}

// extractPermFromAction 从 action 中提取所需权限的前缀
// 例如 "songs.list" → "songs.read"，"playlists.addSongs" → "playlists.write"
func extractPermFromAction(action string) string {
	// 插件间通信映射到 inter-plugin 权限
	if strings.HasPrefix(action, "comm.") {
		return PermInterPlugin
	}

	// 歌曲相关 action 映射到具体权限
	switch action {
	case "songs.list", "songs.getById", "songs.search", "songs.organizePreview",
		"songs.localLibrary", "songs.inspectLocalFile", "songs.lookupMetadata", "songs.cancelLocalOperation":
		return PermSongsRead
	case "songs.create", "songs.update", "songs.delete", "songs.download", "songs.setAutoDownload", "songs.organize", "songs.refreshMetadata",
		"songs.ensureFingerprint", "songs.writeLocalMetadata":
		return PermSongsWrite
	}

	// 歌单相关 action 按读写细粒度映射
	switch action {
	case "playlists.list", "playlists.getById", "playlists.getSongs", "playlists.search":
		return PermPlaylistsRead
	case "playlists.create", "playlists.update", "playlists.delete",
		"playlists.addSongs", "playlists.removeSongs", "playlists.reorder", "playlists.replaceSongs":
		return PermPlaylistsWrite
	}

	// 标签相关 action 按读写细粒度映射
	switch action {
	case "tags.list", "tags.getById", "tags.getSongTags", "tags.getPlaylistTags":
		return PermTagsRead
	case "tags.create", "tags.update", "tags.delete", "tags.bindSongs", "tags.unbindSongs", "tags.bindPlaylists", "tags.unbindPlaylists":
		return PermTagsWrite
	}

	// 存储权限
	if strings.HasPrefix(action, "persistent-storage.") {
		return PermPersistentStorage
	}
	if strings.HasPrefix(action, "storage.") {
		return PermStorage
	}

	// 子 JS 环境权限（songloft.jsenv.*）
	if strings.HasPrefix(action, "jsenv.") {
		return PermJSEnv
	}

	// 命令执行权限（songloft.command.*）
	if strings.HasPrefix(action, "command.") {
		return PermCommand
	}

	// 文件系统权限（songloft.fs.*）
	if strings.HasPrefix(action, "fs.") {
		return PermFS
	}

	// 网络 socket 权限（songloft.net.*）
	if strings.HasPrefix(action, "net.") {
		// 入站服务（监听端口 / HTTP 服务）单独要 net:listen：把本机端口暴露给
		// 局域网的风险高于出站连接，必须在 manifest 里显式声明。
		switch action {
		case "net.tcpListen", "net.tcpListenClose",
			"net.httpServe", "net.httpServeClose", "net.httpServeRespond",
			"net.httpServeWrite", "net.httpServeEnd", "net.httpServeAbort":
			return PermNetListen
		}
		return PermNet
	}

	// 宿主转码权限（songloft.transcode.*）
	if strings.HasPrefix(action, "transcode.") {
		return PermTranscode
	}

	// WebSocket 权限（入站 socket.send/close）
	if strings.HasPrefix(action, "websocket.") {
		return PermWebSocket
	}

	// 未明确分类的 action：返回原样，仅对应的通配符声明者能通过。
	// 比如未来新增但未登记到上方 switch 的 playlists.xxx，
	// 只有声明了 playlists.* 的插件会通过。
	return action
}

// handleStorage 处理存储相关的桥接调用
func (h *BridgeHandler) handleStorage(action, data string) (string, error) {
	storageDir := filepath.Join(h.dataDir, h.service.plugin.EntryPath, "data")

	switch action {
	case "storage.get":
		// data 是直接的 key 字符串
		key := data
		if err := validateStorageKey(key); err != nil {
			return "", fmt.Errorf("handleStorage: %w", err)
		}
		content, err := os.ReadFile(filepath.Join(storageDir, key))
		if err != nil {
			if os.IsNotExist(err) {
				return "", nil
			}
			return "", fmt.Errorf("handleStorage: read file: %w", err)
		}
		return string(content), nil

	case "storage.set":
		var req struct {
			Key   string          `json:"key"`
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleStorage: parse set request: %w", err)
		}
		if err := validateStorageKey(req.Key); err != nil {
			return "", fmt.Errorf("handleStorage: %w", err)
		}
		if err := os.MkdirAll(storageDir, 0755); err != nil {
			return "", fmt.Errorf("handleStorage: create dir: %w", err)
		}
		if err := os.WriteFile(filepath.Join(storageDir, req.Key), req.Value, 0644); err != nil {
			return "", fmt.Errorf("handleStorage: write file: %w", err)
		}
		return "", nil

	case "storage.delete":
		// data 是直接的 key 字符串
		key := data
		if err := validateStorageKey(key); err != nil {
			return "", fmt.Errorf("handleStorage: %w", err)
		}
		if err := os.Remove(filepath.Join(storageDir, key)); err != nil && !os.IsNotExist(err) {
			return "", fmt.Errorf("handleStorage: delete file: %w", err)
		}
		return "", nil

	case "storage.keys":
		entries, err := os.ReadDir(storageDir)
		if err != nil {
			if os.IsNotExist(err) {
				return "[]", nil
			}
			return "", fmt.Errorf("handleStorage: read dir: %w", err)
		}
		keys := make([]string, 0, len(entries))
		for _, entry := range entries {
			if !entry.IsDir() {
				keys = append(keys, entry.Name())
			}
		}
		result, err := json.Marshal(keys)
		if err != nil {
			return "", fmt.Errorf("handleStorage: marshal keys: %w", err)
		}
		return string(result), nil

	default:
		return "", fmt.Errorf("handleStorage: unknown action: %s", action)
	}
}

const maxPersistentStorageBytes int64 = 10 << 20 // 10MB per plugin

func (h *BridgeHandler) handlePersistentStorage(action, data string) (string, error) {
	ctx := context.Background()
	repo := h.db.PluginStorageRepository()
	entryPath := h.service.plugin.EntryPath

	switch action {
	case "persistent-storage.get":
		key := data
		if err := validateStorageKey(key); err != nil {
			return "", fmt.Errorf("handlePersistentStorage: %w", err)
		}
		value, err := repo.Get(ctx, entryPath, key)
		if err != nil {
			if errors.Is(err, database.ErrNotFound) {
				return "", nil
			}
			return "", fmt.Errorf("handlePersistentStorage: %w", err)
		}
		return value, nil

	case "persistent-storage.set":
		var req struct {
			Key   string          `json:"key"`
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handlePersistentStorage: parse set request: %w", err)
		}
		if err := validateStorageKey(req.Key); err != nil {
			return "", fmt.Errorf("handlePersistentStorage: %w", err)
		}
		totalSize, err := repo.TotalSize(ctx, entryPath)
		if err != nil {
			return "", fmt.Errorf("handlePersistentStorage: check quota: %w", err)
		}
		newValueSize := int64(len(req.Value))
		if totalSize+newValueSize > maxPersistentStorageBytes {
			return "", fmt.Errorf("handlePersistentStorage: storage quota exceeded (limit %dMB)", maxPersistentStorageBytes>>20)
		}
		if err := repo.Set(ctx, entryPath, req.Key, string(req.Value)); err != nil {
			return "", fmt.Errorf("handlePersistentStorage: %w", err)
		}
		return "", nil

	case "persistent-storage.delete":
		key := data
		if err := validateStorageKey(key); err != nil {
			return "", fmt.Errorf("handlePersistentStorage: %w", err)
		}
		if err := repo.Delete(ctx, entryPath, key); err != nil && !errors.Is(err, database.ErrNotFound) {
			return "", fmt.Errorf("handlePersistentStorage: %w", err)
		}
		return "", nil

	case "persistent-storage.keys":
		keys, err := repo.Keys(ctx, entryPath)
		if err != nil {
			return "", fmt.Errorf("handlePersistentStorage: %w", err)
		}
		result, err := json.Marshal(keys)
		if err != nil {
			return "", fmt.Errorf("handlePersistentStorage: marshal keys: %w", err)
		}
		return string(result), nil

	default:
		return "", fmt.Errorf("handlePersistentStorage: unknown action: %s", action)
	}
}

// validateStorageKey 验证存储 key 的安全性，防止目录遍历
func validateStorageKey(key string) error {
	if key == "" {
		return fmt.Errorf("storage key cannot be empty")
	}
	if strings.Contains(key, "/") || strings.Contains(key, "\\") || strings.Contains(key, "..") {
		return fmt.Errorf("storage key contains invalid characters: %q", key)
	}
	return nil
}

// handleSongs 处理歌曲相关的桥接调用
func (h *BridgeHandler) handleSongs(action, data string) (string, error) {
	ctx := context.Background()

	switch action {
	case "songs.localLibrary", "songs.inspectLocalFile", "songs.ensureFingerprint", "songs.lookupMetadata", "songs.writeLocalMetadata", "songs.cancelLocalOperation":
		return h.handleLocalSongs(action, data)
	case "songs.list":
		var req struct {
			PathPrefix string `json:"pathPrefix"`
			Type       string `json:"type"`
			OrderBy    string `json:"orderBy"`
			Order      string `json:"order"`
			Limit      int    `json:"limit"`
			Offset     int    `json:"offset"`
		}
		if data != "" {
			_ = json.Unmarshal([]byte(data), &req)
		}
		if req.Limit <= 0 {
			req.Limit = 20
		}
		filter := &database.SongFilter{
			PathPrefix: req.PathPrefix,
			Type:       req.Type,
			OrderBy:    req.OrderBy,
			Order:      req.Order,
			Limit:      req.Limit,
			Offset:     req.Offset,
		}
		songs, err := h.db.SongRepository().List(ctx, filter)
		if err != nil {
			return "", fmt.Errorf("handleSongs: list: %w", err)
		}
		result, err := json.Marshal(songs)
		if err != nil {
			return "", fmt.Errorf("handleSongs: marshal list: %w", err)
		}
		return string(result), nil

	case "songs.getById":
		var req struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleSongs: parse getById: %w", err)
		}
		song, err := h.db.SongRepository().GetByID(ctx, req.ID)
		if err != nil {
			return "", fmt.Errorf("handleSongs: getById: %w", err)
		}
		result, err := json.Marshal(song)
		if err != nil {
			return "", fmt.Errorf("handleSongs: marshal getById: %w", err)
		}
		return string(result), nil

	case "songs.search":
		var req struct {
			Query  string `json:"query"`
			Limit  int    `json:"limit"`
			Offset int    `json:"offset"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleSongs: parse search: %w", err)
		}
		if req.Limit <= 0 {
			req.Limit = 20
		}
		filter := &database.SongFilter{
			Keyword: req.Query,
			Limit:   req.Limit,
			Offset:  req.Offset,
		}
		songs, err := h.db.SongRepository().List(ctx, filter)
		if err != nil {
			return "", fmt.Errorf("handleSongs: search: %w", err)
		}
		result, err := json.Marshal(songs)
		if err != nil {
			return "", fmt.Errorf("handleSongs: marshal search: %w", err)
		}
		return string(result), nil

	case "songs.download":
		if h.songDownloader == nil {
			return "", fmt.Errorf("handleSongs: download service not configured")
		}
		var req struct {
			SongID        int64  `json:"song_id"`
			TargetDir     string `json:"target_dir"`
			PathTemplate  string `json:"path_template"`
			EmbedMetadata *bool  `json:"embed_metadata"`
			Format        string `json:"format"`
			Quality       string `json:"quality"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleSongs: parse download: %w", err)
		}
		embedMeta := true
		if req.EmbedMetadata != nil {
			embedMeta = *req.EmbedMetadata
		}
		dlResult, err := h.songDownloader.Download(ctx, req.SongID, services.SongDownloadOptions{
			TargetDir:     req.TargetDir,
			PathTemplate:  req.PathTemplate,
			EmbedMetadata: embedMeta,
			Format:        req.Format,
			Quality:       req.Quality,
		})
		if err != nil {
			return "", fmt.Errorf("handleSongs: download: %w", err)
		}
		result, err := json.Marshal(dlResult)
		if err != nil {
			return "", fmt.Errorf("handleSongs: marshal download: %w", err)
		}
		return string(result), nil

	case "songs.setAutoDownload":
		if h.songDownloader == nil {
			return "", fmt.Errorf("handleSongs: download service not configured")
		}
		var config services.AutoDownloadConfig
		if err := json.Unmarshal([]byte(data), &config); err != nil {
			return "", fmt.Errorf("handleSongs: parse auto-download config: %w", err)
		}
		h.songDownloader.SetAutoDownloadConfig(&config)
		return "", nil

	case "songs.refreshMetadata":
		if h.metadataRefresher == nil {
			return "", fmt.Errorf("handleSongs: metadata refresher not configured")
		}
		var req struct {
			SongIDs []int64 `json:"songIds"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleSongs: parse refreshMetadata: %w", err)
		}
		const maxRefreshBatch = 200
		if len(req.SongIDs) > maxRefreshBatch {
			slog.Warn("songs.refreshMetadata: truncating to max batch size",
				"requested", len(req.SongIDs), "max", maxRefreshBatch,
				"plugin", h.service.plugin.EntryPath)
			req.SongIDs = req.SongIDs[:maxRefreshBatch]
		}
		songs, err := h.db.SongRepository().ListByIDs(ctx, req.SongIDs)
		if err != nil {
			return "", fmt.Errorf("handleSongs: refreshMetadata listByIDs: %w", err)
		}
		entryPath := h.service.plugin.EntryPath
		accepted := make([]*models.Song, 0, len(songs))
		for _, song := range songs {
			if song.PluginEntryPath == entryPath {
				accepted = append(accepted, song)
			}
		}
		skipped := len(req.SongIDs) - len(accepted)
		go func() {
			for _, song := range accepted {
				refreshCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				h.metadataRefresher.RefreshSong(refreshCtx, song, "", nil)
				cancel()
			}
		}()
		result, _ := json.Marshal(map[string]int{"accepted": len(accepted), "skipped": skipped})
		return string(result), nil

	case "songs.organizePreview":
		if h.songService == nil {
			return "", fmt.Errorf("handleSongs: song service not configured")
		}
		var req struct {
			Items []services.OrganizeItem `json:"items"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleSongs: parse organizePreview: %w", err)
		}
		results := h.songService.PreviewOrganize(ctx, req.Items)
		out, err := json.Marshal(results)
		if err != nil {
			return "", fmt.Errorf("handleSongs: marshal organizePreview: %w", err)
		}
		return string(out), nil

	case "songs.organize":
		if h.songService == nil {
			return "", fmt.Errorf("handleSongs: song service not configured")
		}
		var req struct {
			Items []services.OrganizeItem `json:"items"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleSongs: parse organize: %w", err)
		}
		results := h.songService.OrganizeSongs(ctx, req.Items)
		out, err := json.Marshal(results)
		if err != nil {
			return "", fmt.Errorf("handleSongs: marshal organize: %w", err)
		}
		return string(out), nil

	case "songs.create":
		if h.songService == nil {
			return "", fmt.Errorf("handleSongs: song service not configured")
		}
		var req struct {
			ProbeMetadata *bool `json:"probeMetadata"`
			Songs         []struct {
				URL            string  `json:"url"`
				Title          string  `json:"title"`
				Artist         string  `json:"artist"`
				Album          string  `json:"album"`
				CoverURL       string  `json:"coverUrl"`
				Duration       float64 `json:"duration"`
				SourceData     string  `json:"sourceData"`
				DedupKey       string  `json:"dedupKey"`
				Lyric          string  `json:"lyric"`
				LyricSource    string  `json:"lyricSource"`
				LyricRemoteURL string  `json:"lyricRemoteUrl"`
				IsVideo        bool    `json:"isVideo"`
			} `json:"songs"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleSongs: parse create: %w", err)
		}
		inputs := make([]services.RemoteSongInput, len(req.Songs))
		for i, s := range req.Songs {
			inputs[i] = services.RemoteSongInput{
				URL:             s.URL,
				Title:           s.Title,
				Artist:          s.Artist,
				Album:           s.Album,
				CoverURL:        s.CoverURL,
				Duration:        s.Duration,
				PluginEntryPath: h.service.plugin.EntryPath,
				SourceData:      s.SourceData,
				DedupKey:        s.DedupKey,
				Lyric:           s.Lyric,
				LyricSource:     s.LyricSource,
				LyricRemoteURL:  s.LyricRemoteURL,
				IsVideo:         s.IsVideo,
			}
		}
		songs, err := h.songService.AddRemoteSongs(ctx, inputs)
		if err != nil {
			return "", fmt.Errorf("handleSongs: create: %w", err)
		}
		// 与 HTTP 导入路径一致：导入即探测缺失的技术元数据（duration 等）。wendav 等 WebDAV
		// 音源无法自带时长，不探测则 duration 长期为 0，MIot 插件无法注册切歌定时器，表现为
		// 「单曲循环、不推进列表」（songloft-org/songloft#437）。桥接路径暂无下载闸门，传 nil
		// 不让路；inflight 去重 + 并发上限已足够收敛占用。
		if req.ProbeMetadata == nil || *req.ProbeMetadata {
			h.metadataRefresher.RefreshSongsBackground(songs, nil)
		}
		result, err := json.Marshal(songs)
		if err != nil {
			return "", fmt.Errorf("handleSongs: marshal create: %w", err)
		}
		return string(result), nil

	case "songs.update":
		if h.songService == nil {
			return "", fmt.Errorf("handleSongs: song service not configured")
		}
		var req struct {
			ID       int64    `json:"id"`
			Title    *string  `json:"title"`
			Artist   *string  `json:"artist"`
			Album    *string  `json:"album"`
			URL      *string  `json:"url"`
			CoverURL *string  `json:"coverUrl"`
			Duration *float64 `json:"duration"`
			Rating   *int     `json:"rating"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleSongs: parse update: %w", err)
		}
		song, err := h.db.SongRepository().GetByID(ctx, req.ID)
		if err != nil {
			return "", fmt.Errorf("handleSongs: update getById: %w", err)
		}
		if req.Title != nil {
			song.Title = *req.Title
		}
		if req.Artist != nil {
			song.Artist = *req.Artist
		}
		if req.Album != nil {
			song.Album = *req.Album
		}
		if req.URL != nil {
			song.URL = *req.URL
		}
		if req.CoverURL != nil {
			song.CoverURL = *req.CoverURL
		}
		if req.Duration != nil {
			song.Duration = *req.Duration
		}
		if req.Rating != nil {
			if *req.Rating < 0 || *req.Rating > 100 {
				return "", fmt.Errorf("handleSongs: update rating out of range [0, 100]: %d", *req.Rating)
			}
			song.Rating = *req.Rating
		}
		song.UpdatedAt = time.Now()
		if err := h.songService.UpdateUserSong(ctx, song); err != nil {
			return "", fmt.Errorf("handleSongs: update: %w", err)
		}
		result, err := json.Marshal(song)
		if err != nil {
			return "", fmt.Errorf("handleSongs: marshal update: %w", err)
		}
		return string(result), nil

	case "songs.delete":
		if h.songService == nil {
			return "", fmt.Errorf("handleSongs: song service not configured")
		}
		var req struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleSongs: parse delete: %w", err)
		}
		if err := h.songService.Delete(ctx, req.ID, false); err != nil {
			return "", fmt.Errorf("handleSongs: delete: %w", err)
		}
		return "", nil

	default:
		return "", fmt.Errorf("handleSongs: unknown action: %s", action)
	}
}

// handlePlaylists 处理歌单相关的桥接调用
func (h *BridgeHandler) handlePlaylists(action, data string) (string, error) {
	ctx := context.Background()

	switch action {
	case "playlists.list":
		playlists, err := h.db.PlaylistRepository().List(ctx, &database.PlaylistFilter{})
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: list: %w", err)
		}
		result, err := json.Marshal(playlists)
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: marshal list: %w", err)
		}
		return string(result), nil

	case "playlists.getById":
		var req struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handlePlaylists: parse getById: %w", err)
		}
		playlist, err := h.db.PlaylistRepository().GetByID(ctx, req.ID)
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: getById: %w", err)
		}
		result, err := json.Marshal(playlist)
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: marshal getById: %w", err)
		}
		return string(result), nil

	case "playlists.getSongs":
		var req struct {
			ID      int64 `json:"id"`
			Limit   int   `json:"limit"`
			Offset  int   `json:"offset"`
			Options struct {
				Limit  int    `json:"limit"`
				Offset int    `json:"offset"`
				Brief  bool   `json:"brief"`
				Sort   string `json:"sort"`
				Order  string `json:"order"`
			} `json:"options"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handlePlaylists: parse getSongs: %w", err)
		}
		// 优先使用 options 中的 limit/offset
		limit := req.Limit
		offset := req.Offset
		if req.Options.Limit > 0 {
			limit = req.Options.Limit
		}
		if req.Options.Offset > 0 {
			offset = req.Options.Offset
		}
		if limit <= 0 {
			limit = 100000
		}
		songs, err := h.db.PlaylistSongRepository().GetSongsFiltered(ctx, req.ID, database.PlaylistSongFilter{
			OrderBy: req.Options.Sort,
			Order:   req.Options.Order,
			Limit:   limit,
			Offset:  offset,
		})
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: getSongs: %w", err)
		}
		slog.Info("bridge playlists.getSongs",
			"playlistID", req.ID, "limit", limit, "offset", offset,
			"sort", req.Options.Sort, "order", req.Options.Order,
			"count", len(songs), "brief", req.Options.Brief)
		if req.Options.Brief {
			briefs := make([]models.SongBrief, len(songs))
			for i, s := range songs {
				briefs[i] = s.Brief()
			}
			result, err := json.Marshal(briefs)
			if err != nil {
				return "", fmt.Errorf("handlePlaylists: marshal getSongs brief: %w", err)
			}
			return string(result), nil
		}
		result, err := json.Marshal(songs)
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: marshal getSongs: %w", err)
		}
		return string(result), nil

	case "playlists.search":
		var req struct {
			Query  string `json:"query"`
			Limit  int    `json:"limit"`
			Offset int    `json:"offset"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handlePlaylists: parse search: %w", err)
		}
		if req.Limit <= 0 {
			req.Limit = 20
		}
		filter := &database.PlaylistFilter{
			Keyword: req.Query,
			Limit:   req.Limit,
			Offset:  req.Offset,
		}
		playlists, err := h.db.PlaylistRepository().List(ctx, filter)
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: search: %w", err)
		}
		result, err := json.Marshal(playlists)
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: marshal search: %w", err)
		}
		return string(result), nil

	case "playlists.create":
		if h.playlistService == nil {
			return "", fmt.Errorf("handlePlaylists: playlist service not configured")
		}
		var req struct {
			Name        string `json:"name"`
			Type        string `json:"type"`
			Description string `json:"description"`
			CoverURL    string `json:"coverUrl"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handlePlaylists: parse create: %w", err)
		}
		playlist := &models.Playlist{
			Name:        req.Name,
			Type:        req.Type,
			Description: req.Description,
			CoverURL:    req.CoverURL,
		}
		if playlist.Type == "" {
			playlist.Type = "normal"
		}
		if err := h.playlistService.Create(ctx, playlist); err != nil {
			return "", fmt.Errorf("handlePlaylists: create: %w", err)
		}
		result, err := json.Marshal(playlist)
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: marshal create: %w", err)
		}
		return string(result), nil

	case "playlists.update":
		if h.playlistService == nil {
			return "", fmt.Errorf("handlePlaylists: playlist service not configured")
		}
		var req struct {
			ID          int64   `json:"id"`
			Name        *string `json:"name"`
			Description *string `json:"description"`
			CoverURL    *string `json:"coverUrl"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handlePlaylists: parse update: %w", err)
		}
		playlist, err := h.db.PlaylistRepository().GetByID(ctx, req.ID)
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: update getById: %w", err)
		}
		if req.Name != nil {
			playlist.Name = *req.Name
		}
		if req.Description != nil {
			playlist.Description = *req.Description
		}
		if req.CoverURL != nil {
			playlist.CoverURL = *req.CoverURL
		}
		if err := h.playlistService.Update(ctx, playlist); err != nil {
			return "", fmt.Errorf("handlePlaylists: update: %w", err)
		}
		result, err := json.Marshal(playlist)
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: marshal update: %w", err)
		}
		return string(result), nil

	case "playlists.delete":
		if h.playlistService == nil {
			return "", fmt.Errorf("handlePlaylists: playlist service not configured")
		}
		var req struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handlePlaylists: parse delete: %w", err)
		}
		if err := h.playlistService.Delete(ctx, req.ID); err != nil {
			return "", fmt.Errorf("handlePlaylists: delete: %w", err)
		}
		return "", nil

	case "playlists.addSongs":
		if h.playlistService == nil {
			return "", fmt.Errorf("handlePlaylists: playlist service not configured")
		}
		var req struct {
			ID      int64   `json:"id"`
			SongIDs []int64 `json:"songIds"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handlePlaylists: parse addSongs: %w", err)
		}
		added, skipped, err := h.playlistService.AddSongs(ctx, req.ID, req.SongIDs)
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: addSongs: %w", err)
		}
		result, err := json.Marshal(map[string]int{"added": added, "skipped": skipped})
		if err != nil {
			return "", fmt.Errorf("handlePlaylists: marshal addSongs: %w", err)
		}
		return string(result), nil

	case "playlists.removeSongs":
		if h.playlistService == nil {
			return "", fmt.Errorf("handlePlaylists: playlist service not configured")
		}
		var req struct {
			ID      int64   `json:"id"`
			SongIDs []int64 `json:"songIds"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handlePlaylists: parse removeSongs: %w", err)
		}
		for _, songID := range req.SongIDs {
			if err := h.playlistService.RemoveSong(ctx, req.ID, songID); err != nil {
				if errors.Is(err, database.ErrNotFound) {
					continue
				}
				return "", fmt.Errorf("handlePlaylists: removeSongs (songId=%d): %w", songID, err)
			}
		}
		return "", nil

	case "playlists.replaceSongs":
		if h.playlistService == nil {
			return "", fmt.Errorf("playlist service not configured")
		}
		var req struct {
			ID      int64   `json:"id"`
			SongIDs []int64 `json:"songIds"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", err
		}
		if req.SongIDs == nil {
			return "", fmt.Errorf("songIds must be an array")
		}
		if err := h.playlistService.ReplaceSongs(ctx, req.ID, req.SongIDs); err != nil {
			return "", err
		}
		return "", nil

	case "playlists.reorder":
		if h.playlistService == nil {
			return "", fmt.Errorf("handlePlaylists: playlist service not configured")
		}
		var req struct {
			ID      int64   `json:"id"`
			SongIDs []int64 `json:"songIds"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handlePlaylists: parse reorder: %w", err)
		}
		if err := h.playlistService.ReorderSongs(ctx, req.ID, req.SongIDs); err != nil {
			return "", fmt.Errorf("handlePlaylists: reorder: %w", err)
		}
		return "", nil

	default:
		return "", fmt.Errorf("handlePlaylists: unknown action: %s", action)
	}
}

// handleTags 处理标签相关的桥接调用
func (h *BridgeHandler) handleTags(action, data string) (string, error) {
	ctx := context.Background()

	if h.songTagService == nil {
		return "", fmt.Errorf("handleTags: songTagService not configured")
	}

	switch action {
	case "tags.list":
		var req struct {
			Keyword string `json:"keyword"`
			OrderBy string `json:"orderBy"`
			Order   string `json:"order"`
			Limit   int    `json:"limit"`
			Offset  int    `json:"offset"`
		}
		if data != "" {
			_ = json.Unmarshal([]byte(data), &req)
		}
		if req.Limit <= 0 {
			req.Limit = 100
		}
		tags, err := h.songTagService.List(ctx, req.Keyword, req.OrderBy, req.Order, req.Limit, req.Offset)
		if err != nil {
			return "", fmt.Errorf("handleTags: list: %w", err)
		}
		result, err := json.Marshal(tags)
		if err != nil {
			return "", fmt.Errorf("handleTags: marshal list: %w", err)
		}
		return string(result), nil

	case "tags.getById":
		var req struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleTags: parse getById: %w", err)
		}
		tag, err := h.songTagService.GetByID(ctx, req.ID)
		if err != nil {
			return "", fmt.Errorf("handleTags: getById: %w", err)
		}
		result, err := json.Marshal(tag)
		if err != nil {
			return "", fmt.Errorf("handleTags: marshal getById: %w", err)
		}
		return string(result), nil

	case "tags.create":
		var req struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleTags: parse create: %w", err)
		}
		tag, err := h.songTagService.Create(ctx, req.Name, req.Color)
		if err != nil {
			return "", fmt.Errorf("handleTags: create: %w", err)
		}
		result, err := json.Marshal(tag)
		if err != nil {
			return "", fmt.Errorf("handleTags: marshal create: %w", err)
		}
		return string(result), nil

	case "tags.update":
		var req struct {
			ID    int64  `json:"id"`
			Name  string `json:"name"`
			Color string `json:"color"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleTags: parse update: %w", err)
		}
		if err := h.songTagService.Update(ctx, req.ID, req.Name, req.Color); err != nil {
			return "", fmt.Errorf("handleTags: update: %w", err)
		}
		return "", nil

	case "tags.delete":
		var req struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleTags: parse delete: %w", err)
		}
		if err := h.songTagService.Delete(ctx, req.ID); err != nil {
			return "", fmt.Errorf("handleTags: delete: %w", err)
		}
		return "", nil

	case "tags.getSongTags":
		var req struct {
			SongID int64 `json:"songId"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleTags: parse getSongTags: %w", err)
		}
		tags, err := h.songTagService.GetSongTags(ctx, req.SongID)
		if err != nil {
			return "", fmt.Errorf("handleTags: getSongTags: %w", err)
		}
		result, err := json.Marshal(tags)
		if err != nil {
			return "", fmt.Errorf("handleTags: marshal getSongTags: %w", err)
		}
		return string(result), nil

	case "tags.getPlaylistTags":
		var req struct {
			PlaylistID int64 `json:"playlistId"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", err
		}
		tags, err := h.songTagService.GetPlaylistTags(ctx, req.PlaylistID)
		if err != nil {
			return "", err
		}
		result, err := json.Marshal(tags)
		return string(result), err

	case "tags.bindPlaylists", "tags.unbindPlaylists":
		var req struct {
			TagID       int64   `json:"tagId"`
			PlaylistIDs []int64 `json:"playlistIds"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", err
		}
		unbind := action == "tags.unbindPlaylists"
		count, err := h.songTagService.BindPlaylists(ctx, req.TagID, req.PlaylistIDs, unbind)
		if err != nil {
			return "", err
		}
		key := "bound"
		if unbind {
			key = "unbound"
		}
		result, err := json.Marshal(map[string]int{key: count})
		return string(result), err

	case "tags.bindSongs":
		var req struct {
			TagID   int64   `json:"tagId"`
			SongIDs []int64 `json:"songIds"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleTags: parse bindSongs: %w", err)
		}
		bound, err := h.songTagService.BatchBind(ctx, req.TagID, req.SongIDs)
		if err != nil {
			return "", fmt.Errorf("handleTags: bindSongs: %w", err)
		}
		result, err := json.Marshal(map[string]int{"bound": bound})
		if err != nil {
			return "", fmt.Errorf("handleTags: marshal bindSongs: %w", err)
		}
		return string(result), nil

	case "tags.unbindSongs":
		var req struct {
			TagID   int64   `json:"tagId"`
			SongIDs []int64 `json:"songIds"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", fmt.Errorf("handleTags: parse unbindSongs: %w", err)
		}
		unbound, err := h.songTagService.BatchUnbind(ctx, req.TagID, req.SongIDs)
		if err != nil {
			return "", fmt.Errorf("handleTags: unbindSongs: %w", err)
		}
		result, err := json.Marshal(map[string]int{"unbound": unbound})
		if err != nil {
			return "", fmt.Errorf("handleTags: marshal unbindSongs: %w", err)
		}
		return string(result), nil

	default:
		return "", fmt.Errorf("handleTags: unknown action: %s", action)
	}
}

// handlePlugin 处理插件自身信息相关的桥接调用（无需权限检查）
func (h *BridgeHandler) handlePlugin(action, data string) (string, error) {
	switch action {
	case "plugin.getToken":
		return h.pluginToken, nil

	case "plugin.getHostUrl":
		return hostBaseURL("localhost", h.hostPort(), h.basePath), nil

	case "plugin.getNetworkAddresses":
		return getNetworkAddresses(h.hostPort(), h.basePath)

	case "plugin.getFileUrl":
		var req struct {
			FilePath string `json:"filePath"`
		}
		if data != "" {
			_ = json.Unmarshal([]byte(data), &req)
		}
		if req.FilePath == "" {
			return "", fmt.Errorf("plugin.getFileUrl: filePath is required")
		}
		url := fmt.Sprintf("/api/v1/jsplugin/%s/files/%s?access_token=%s",
			h.service.plugin.EntryPath, req.FilePath, h.pluginToken)
		return fmt.Sprintf(`{"url":%q}`, url), nil

	case "plugin.registerPlaylistSongsChange":
		if !CheckPermission(h.permissions, PermPlaylistsRead) {
			return "", fmt.Errorf("permission denied: requires '%s'", PermPlaylistsRead)
		}
		if h.onPlaylistSongsChangeRegister != nil {
			h.onPlaylistSongsChangeRegister(h.service.plugin.EntryPath)
		}
		return "", nil

	case "plugin.unregisterPlaylistSongsChange":
		if h.onPlaylistSongsChangeUnregister != nil {
			h.onPlaylistSongsChangeUnregister(h.service.plugin.EntryPath)
		}
		return "", nil

	case "plugin.registerPlayEvent":
		if h.onPlayEventRegister != nil {
			h.onPlayEventRegister(h.service.plugin.EntryPath)
		}
		return "", nil

	case "plugin.unregisterPlayEvent":
		if h.onPlayEventUnregister != nil {
			h.onPlayEventUnregister(h.service.plugin.EntryPath)
		}
		return "", nil

	case "plugin.registerLyricProvider":
		if h.onLyricProviderRegister != nil {
			h.onLyricProviderRegister(h.service.plugin.EntryPath)
		}
		return "", nil

	case "plugin.unregisterLyricProvider":
		if h.onLyricProviderUnregister != nil {
			h.onLyricProviderUnregister(h.service.plugin.EntryPath)
		}
		return "", nil

	case "plugin.registerMediaPlayerProvider":
		options := struct {
			Version int `json:"protocol_version"`
		}{Version: 1}
		if (data != "" && json.Unmarshal([]byte(data), &options) != nil) || (options.Version != 1 && options.Version != 2) {
			return "", errors.New("unsupported media player protocol")
		}
		if h.onMediaPlayerProviderRegister != nil {
			h.onMediaPlayerProviderRegister(h.service.plugin.EntryPath, options.Version)
		}
		return "", nil

	case "plugin.mediaPlayerChanged":
		if h.onMediaPlayerChange != nil {
			h.onMediaPlayerChange(h.service.plugin.EntryPath)
		}
		return "", nil

	case "plugin.registerCoverProvider":
		if h.onCoverProviderRegister != nil {
			h.onCoverProviderRegister(h.service.plugin.EntryPath)
		}
		return "", nil

	case "plugin.unregisterCoverProvider":
		if h.onCoverProviderUnregister != nil {
			h.onCoverProviderUnregister(h.service.plugin.EntryPath)
		}
		return "", nil

	default:
		return "", fmt.Errorf("handlePlugin: unknown action: %s", action)
	}
}

func hostBaseURL(host, port, basePath string) string {
	u := url.URL{Scheme: "http", Host: net.JoinHostPort(host, port), Path: basePath}
	return u.String()
}

// getNetworkAddresses 返回本机局域网可达的 IPv4 服务基础 URL，192.168.x.x 优先。
// 过滤规则：排除回环、IPv6、Docker 虚拟网桥接口、172.16.0.0/12 网段（Docker 默认使用）。
func getNetworkAddresses(port, basePath string) (string, error) {
	// 172.16.0.0/12 几乎全被 Docker bridge 占用，排除
	docker12 := net.IPNet{IP: net.IP{172, 16, 0, 0}, Mask: net.CIDRMask(12, 32)}

	ifaces, err := net.Interfaces()
	if err != nil {
		return "[]", nil
	}

	var preferred, others []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(iface.Name)
		if strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") ||
			strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "virbr") {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipNet.IP.To4()
			if ip == nil || docker12.Contains(ip) {
				continue
			}
			url := hostBaseURL(ip.String(), port, basePath)
			if strings.HasPrefix(ip.String(), "192.168.") {
				preferred = append(preferred, url)
			} else {
				others = append(others, url)
			}
		}
	}

	return encodeNetworkAddresses(append(preferred, others...)), nil
}

// encodeNetworkAddresses keeps the bridge contract stable when the runtime
// has no non-Docker interface. A nil slice would otherwise become JSON null,
// while plugins expect an address list and may call array methods on it.
func encodeNetworkAddresses(addresses []string) string {
	if addresses == nil {
		addresses = []string{}
	}
	data, _ := json.Marshal(addresses)
	return string(data)
}

// handleComm 处理插件间通信的桥接调用
func (h *BridgeHandler) handleComm(action, data string) (string, error) {
	comm := NewCommunicator(h.service.scheduler)
	from := h.service.plugin.EntryPath

	var req struct {
		To      string          `json:"to"`
		Action  string          `json:"action"`
		Payload json.RawMessage `json:"payload"`
		Timeout int             `json:"timeout"` // ms, only for call
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return "", fmt.Errorf("parse comm request: %w", err)
	}

	switch action {
	case "comm.send":
		if err := comm.Send(from, req.To, req.Action, req.Payload); err != nil {
			return "", err
		}
		return "", nil

	case "comm.call":
		timeout := time.Duration(req.Timeout) * time.Millisecond
		if timeout <= 0 {
			timeout = DefaultCallTimeout
		}
		resp, err := comm.Call(context.Background(), from, req.To, req.Action, req.Payload, timeout)
		if err != nil {
			return "", err
		}
		resultJSON, err := json.Marshal(resp)
		if err != nil {
			return "", fmt.Errorf("marshal comm response: %w", err)
		}
		return string(resultJSON), nil

	default:
		return "", fmt.Errorf("unknown comm action: %s", action)
	}
}

// === handleJSEnv: 子 JS 环境桥接 ===
//
// JS 侧只传 plugin-local `name`，桥接端拼成 `<rootEnvID>::<name>`，pluginID 沿用 root env 的，
// 这样 DestroyPluginEnvs(pluginID) 能自动连子 env 一并回收。
//
// 错误传递哲学：与 storage/songs 不同，jsenv.* 把错误也 marshal 进 JSON 返回 ({"error":"..."})，
// 让 JS 侧能识别（__go_bridge 自身错误会被吞返回 ""）。

type jsEnvEventJSON struct {
	Name string `json:"name"`
	Data string `json:"data"`
}

type jsEnvResultJSON struct {
	Result string           `json:"result"`
	Events []jsEnvEventJSON `json:"events"`
	Error  string           `json:"error,omitempty"`
}

type jsEnvCallJSON struct {
	Name       string   `json:"name"`
	Code       string   `json:"code"`
	TimeoutMs  int64    `json:"timeoutMs"`
	WaitEvents []string `json:"waitEvents"`
}

type jsEnvParallelResultJSON struct {
	SuccessIndex int              `json:"successIndex"`
	Result       *jsEnvResultJSON `json:"result,omitempty"`
	Errors       []string         `json:"errors"`
}

// qualifyEnvName 校验并把 plugin-local name 拼成 fully-qualified envID
func (h *BridgeHandler) qualifyEnvName(name string) (string, error) {
	if name == "" || strings.Contains(name, "::") || strings.Contains(name, "/") {
		return "", fmt.Errorf("invalid env name: %q", name)
	}
	return h.service.envID + "::" + name, nil
}

// toJSONResult 将 *ExecuteResult 转成 TS 友好的 jsEnvResultJSON
func toJSONResult(r *jsruntime.ExecuteResult, errMsg string) *jsEnvResultJSON {
	out := &jsEnvResultJSON{Error: errMsg}
	if r != nil {
		out.Result = r.Result
		out.Events = make([]jsEnvEventJSON, 0, len(r.Events))
		for _, evt := range r.Events {
			out.Events = append(out.Events, jsEnvEventJSON{Name: evt.Name, Data: evt.Data})
		}
	}
	if out.Events == nil {
		out.Events = []jsEnvEventJSON{}
	}
	return out
}

// marshalJSONOrErr 将任意结构 marshal 为字符串，marshal 失败时返回 ("", err)
func marshalJSONOrErr(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("marshal jsenv response: %w", err)
	}
	return string(b), nil
}

func (h *BridgeHandler) handleJSEnv(action, data string) (string, error) {
	mgr := h.service.jsManager
	pluginID := h.service.plugin.ID

	switch action {
	case "jsenv.create":
		var req struct {
			Name     string `json:"name"`
			InitCode string `json:"initCode"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return marshalJSONOrErr(map[string]string{"error": "parse request: " + err.Error()})
		}
		fullID, err := h.qualifyEnvName(req.Name)
		if err != nil {
			return marshalJSONOrErr(map[string]string{"error": err.Error()})
		}
		if err := mgr.CreateEnv(fullID, req.InitCode, pluginID); err != nil {
			return marshalJSONOrErr(map[string]string{"error": err.Error()})
		}
		// 子环境继承父插件的 TLS 策略：它跑的是同一个插件的代码，同一份 manifest 权限。
		// 不继承会让「插件在子 worker 里发请求」莫名其妙地校验失败。
		if err := mgr.SetAllowInsecureTLS(fullID, CheckPermission(h.permissions, PermNetInsecureTLS)); err != nil {
			slog.Warn("set insecure TLS policy for child env failed", "env", fullID, "error", err)
		}
		return marshalJSONOrErr(map[string]string{"envName": req.Name})

	case "jsenv.execute":
		var req jsEnvCallJSON
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return marshalJSONOrErr(toJSONResult(nil, "parse request: "+err.Error()))
		}
		fullID, err := h.qualifyEnvName(req.Name)
		if err != nil {
			return marshalJSONOrErr(toJSONResult(nil, err.Error()))
		}
		// 插件主动调用 jsenv.execute（如插件多 worker 协作），不接受外部取消
		res, err := mgr.ExecuteJS(context.Background(), fullID, req.Code, req.TimeoutMs)
		errMsg := ""
		if err != nil {
			errMsg = err.Error()
		}
		return marshalJSONOrErr(toJSONResult(res, errMsg))

	case "jsenv.executeWait":
		var req jsEnvCallJSON
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return marshalJSONOrErr(toJSONResult(nil, "parse request: "+err.Error()))
		}
		fullID, err := h.qualifyEnvName(req.Name)
		if err != nil {
			return marshalJSONOrErr(toJSONResult(nil, err.Error()))
		}
		res, err := mgr.ExecuteJSAndWaitEvents(context.Background(), fullID, req.Code, req.TimeoutMs, req.WaitEvents)
		errMsg := ""
		if err != nil {
			errMsg = err.Error()
		}
		return marshalJSONOrErr(toJSONResult(res, errMsg))

	case "jsenv.executeParallel":
		var req struct {
			Calls         []jsEnvCallJSON `json:"calls"`
			MaxConcurrent int             `json:"maxConcurrent"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return marshalJSONOrErr(jsEnvParallelResultJSON{SuccessIndex: -1, Errors: []string{"parse request: " + err.Error()}})
		}
		calls := make([]jsruntime.ParallelCall, 0, len(req.Calls))
		for _, c := range req.Calls {
			fullID, err := h.qualifyEnvName(c.Name)
			if err != nil {
				return marshalJSONOrErr(jsEnvParallelResultJSON{SuccessIndex: -1, Errors: []string{err.Error()}})
			}
			calls = append(calls, jsruntime.ParallelCall{
				EnvID:          fullID,
				Code:           c.Code,
				TimeoutMs:      c.TimeoutMs,
				WaitEventNames: c.WaitEvents,
			})
		}
		idx, res, errs := mgr.ExecuteJSParallel(calls, req.MaxConcurrent)
		out := jsEnvParallelResultJSON{SuccessIndex: idx, Errors: errs}
		if errs == nil {
			out.Errors = []string{}
		}
		if res != nil {
			out.Result = toJSONResult(res, "")
		}
		return marshalJSONOrErr(out)

	case "jsenv.destroy":
		var req struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			return "", nil // 忽略 parse 错误，destroy 是 best-effort
		}
		fullID, err := h.qualifyEnvName(req.Name)
		if err != nil {
			return "", nil
		}
		_ = mgr.DestroyEnv(fullID) // not-found 不报错
		return "", nil

	case "jsenv.list":
		// 列出本插件所有子 env 的 plugin-local name（去掉 prefix）
		prefix := h.service.envID + "::"
		// 这里没有公开 API 可枚举 envIDs；通过反向遍历 pluginEnvs 不可达。
		// 折中：返回空列表（list 是 optional），未来可加 mgr.ListEnvsByPlugin(pluginID)。
		// 占位实现：返回 []。
		_ = prefix
		return "[]", nil

	default:
		return marshalJSONOrErr(map[string]string{"error": "unknown jsenv action: " + action})
	}
}
