import { DurableObject } from "cloudflare:workers";

const MAX_APPS = 4;
const MAX_MSG = 65535;
const MAX_MSGS_PER_SEC = 200;
const MAX_BYTES_PER_SEC = 4 * 1024 * 1024;

const OPEN = 0x01;
const DATA = 0x02;
const CLOSE = 0x03;
const ALLOW = 0x04;
const MAX_ALLOW = 4095;
// bridge がいない間に、アプリ接続ごとに持っておく DATA の上限。
// アプリは開いた直後に Noise IK の1通目（32+48+16 = 96バイト、中身は空）を1通だけ送り、
// bridge の返事を待つ。上限はその数倍にとどめ、接続の attachment（2,048バイトまで）に16進で収める。
const MAX_HELD = 4;
const MAX_HELD_BYTES = 512;

const hex = (u) => Array.from(u, (b) => b.toString(16).padStart(2, "0")).join("");
const unhex = (h) => Uint8Array.from(h.match(/../g), (x) => parseInt(x, 16));

// 1部屋 = 1つの Durable Object。bridge 1本とアプリ最大4本の WebSocket を Hibernation API で持つ。
// 接続ごとの役割と ID は serializeAttachment に置く（Hibernation で消えない）。
export class Room extends DurableObject {
  // 毎秒の上限の数え方は、接続が起きている間だけ持つメモリ上の値。
  rate = new WeakMap();

  constructor(ctx, env) {
    super(ctx, env);
    ctx.blockConcurrencyWhile(async () => {
      const stored = await ctx.storage.get("allow");
      this.allow = Array.isArray(stored) ? new Set(stored) : undefined;
    });
  }

  // 今つながっている bridge（置き換え済み・閉じかけのものは除く）。
  bridge(except) {
    return (
      this.ctx
        .getWebSockets("bridge")
        .find((w) => w !== except && w.readyState === 1 && !w.deserializeAttachment()?.replaced) ?? null
    );
  }

  async fetch(request) {
    const role = Number(request.headers.get("x-ikesu-role"));
    const peer = request.headers.get("x-ikesu-id");
    if (role === 1 && this.allow && !this.allow.has(peer)) {
      return new Response("device not allowed", { status: 403 });
    }
    const pair = new WebSocketPair();
    const [client, server] = Object.values(pair);

    if (role === 0) {
      // 新しい bridge が古いものを置き換える。古い bridge の接続 ID は新しい bridge には通じないので、
      // 既存のアプリ接続も切って、つなぎ直させる。
      const olds = this.ctx.getWebSockets("bridge");
      for (const old of olds) {
        old.serializeAttachment({ role: 0, replaced: true });
        try { old.close(1000, "replaced"); } catch {}
      }
      if (olds.length) {
        for (const a of this.ctx.getWebSockets("app")) this.dropApp(a, 1012, "bridge replaced", false);
      }
      this.ctx.acceptWebSocket(server, ["bridge"]);
      server.serializeAttachment({ role: 0 });
      // bridge 不在の間に待っていたアプリ（初めての bridge のとき）へ open を出す。
      // 待っている間に持っていた DATA は、OPEN の直後に届いた順で渡す（BUG-R1）。
      if (!olds.length) {
        for (const a of this.liveApps()) {
          const att = a.deserializeAttachment();
          server.send(this.openFrame(att).buffer);
          if (att.held?.length) {
            for (const h of att.held) server.send(this.dataFrame(att.id, unhex(h)).buffer);
            const { held, ...rest } = att;
            a.serializeAttachment(rest);
          }
        }
      }
      return new Response(null, { status: 101, webSocket: client });
    }

    if (this.liveApps().length >= MAX_APPS && role === 1) {
      // 枠が埋まっていても、同じ端末からの新しい接続なら、その端末の古い接続をすべて切って入れる。
      // 回線が切れたスマホの接続は中継に残り続ける（半開き）。bridge は同じ端末の新しい接続が
      // 認証された時に古いものを切るが、新しい接続が 429 で断られるとその機会が来ない。
      // スマホが4台（= MAX_APPS）だと、その1台は中継の接続のタイムアウトまで戻れなくなる
      // （docs/formal/relay-slots の new-four-phones）。認証済みの接続は bridge が端末ごとに1本しか
      // 残さないので、ここで切るのはその端末自身の接続だけで、別の端末の接続には触らない。
      // 割り切り: ここはタグの照合だけで切る（Noise の認証の前）。その端末のタグを持つ者は、
      // 枠を埋めた上でその端末の接続を切れる。影響はその端末に限られ、タグの持ち主は以前から
      // 枠を埋めて新しい接続を断らせることができた。
      for (const a of this.liveApps()) {
        const old = a.deserializeAttachment();
        if (old?.role === 1 && old.peer === peer) this.dropApp(a, 1000, "replaced by newer connection", true);
      }
    }
    if (this.liveApps().length >= MAX_APPS) {
      return new Response("too many connections", { status: 429 });
    }
    const id = crypto.getRandomValues(new Uint8Array(16));
    const idHex = hex(id);
    const att = {
      role,
      id: idHex,
      peer,
      at: Date.now(),
    };
    this.ctx.acceptWebSocket(server, ["app", "c:" + idHex]);
    server.serializeAttachment(att);

    const bridge = this.bridge();
    if (bridge) {
      bridge.send(this.openFrame(att).buffer);
    } else {
      await this.scheduleWait();
    }
    return new Response(null, { status: 101, webSocket: client });
  }

  // 枠に数えるアプリ接続。中継がすでに切った接続（dropped）は数えない。
  // 応答しないスマホの接続は、こちらから close しても相手の返事が来るまで getWebSockets に残る。
  // それを数えると、切ったはずの接続が枠を埋め続け、つなぎ直しが 429 で断られる。
  liveApps() {
    return this.ctx.getWebSockets("app").filter((w) => !w.deserializeAttachment()?.dropped);
  }

  dataFrame(idHex, body) {
    const out = new Uint8Array(17 + body.byteLength);
    out[0] = DATA;
    out.set(unhex(idHex), 1);
    out.set(body, 17);
    return out;
  }

  openFrame(att) {
    const out = new Uint8Array(1 + 16 + 1 + 16);
    out[0] = OPEN;
    out.set(unhex(att.id), 1);
    out[17] = att.role; // 1 = app, 2 = pair
    out.set(unhex(att.peer), 18);
    return out;
  }

  waitMs() {
    const n = Number(this.env.APP_WAIT_MS);
    return Number.isFinite(n) && n > 0 ? n : 30000;
  }

  async scheduleWait() {
    const cur = await this.ctx.storage.getAlarm();
    if (cur === null) await this.ctx.storage.setAlarm(Date.now() + this.waitMs());
  }

  // bridge がいない間に待たされたアプリのうち、期限を過ぎたものを切る。
  async alarm() {
    if (this.bridge()) return;
    const now = Date.now();
    let next = null;
    for (const a of this.liveApps()) {
      const att = a.deserializeAttachment();
      const due = att.at + this.waitMs();
      if (due <= now) this.dropApp(a, 1013, "bridge unavailable", false);
      else next = next === null ? due : Math.min(next, due);
    }
    if (next !== null) await this.ctx.storage.setAlarm(next);
  }

  // アプリ接続を切る。notify が true なら bridge へ close を送る。
  dropApp(ws, code, reason, notify) {
    const att = ws.deserializeAttachment() || {};
    if (notify && !att.dropped) this.sendClose(att.id);
    ws.serializeAttachment({ ...att, dropped: true });
    try { ws.close(code, reason); } catch {}
  }

  sendClose(idHex) {
    const b = this.bridge();
    if (!b || !idHex) return;
    const out = new Uint8Array(17);
    out[0] = CLOSE;
    out.set(unhex(idHex), 1);
    try { b.send(out.buffer); } catch {}
  }

  overRate(ws, size) {
    const now = Date.now();
    let r = this.rate.get(ws);
    if (!r || now - r.start >= 1000) {
      r = { start: now, msgs: 0, bytes: 0 };
      this.rate.set(ws, r);
    }
    r.msgs++;
    r.bytes += size;
    return r.msgs > MAX_MSGS_PER_SEC || r.bytes > MAX_BYTES_PER_SEC;
  }

  async webSocketMessage(ws, message) {
    const att = ws.deserializeAttachment() || {};
    if (att.role === 0) return await this.fromBridge(ws, message);
    // アプリ: 素の Noise メッセージ1通。
    if (att.dropped) return;
    if (typeof message === "string") return this.dropApp(ws, 1003, "binary only", true);
    if (message.byteLength > MAX_MSG) return this.dropApp(ws, 1009, "message too big", true);
    if (this.overRate(ws, message.byteLength)) return this.dropApp(ws, 1008, "rate limit", true);
    const b = this.bridge();
    if (!b) {
      // bridge が来るまで持つ（BUG-R1）。捨てると、アプリは握手の1通目を送り終えたまま
      // 返事を待ち続ける。上限を超えたら切る。持てない分を黙って捨てない。
      const held = att.held ?? [];
      const bytes = held.reduce((n, h) => n + h.length / 2, 0) + message.byteLength;
      if (held.length >= MAX_HELD || bytes > MAX_HELD_BYTES) return this.dropApp(ws, 1008, "too much data before bridge", true);
      ws.serializeAttachment({ ...att, held: [...held, hex(new Uint8Array(message))] });
      return;
    }
    b.send(this.dataFrame(att.id, new Uint8Array(message)).buffer);
  }

  async fromBridge(ws, message) {
    if (this.bridge() !== ws) return;
    if (typeof message === "string" || message.byteLength < 17) {
      return ws.close(1002, "bad frame");
    }
    const frame = new Uint8Array(message);
    const type = frame[0];
    if (type === ALLOW) return await this.setAllow(ws, frame);
    if (type !== DATA && !(type === CLOSE && frame.byteLength === 17)) return;
    const [app] = this.ctx.getWebSockets("c:" + hex(frame.subarray(1, 17)));
    if (!app) return;
    if (type === DATA) {
      const body = frame.subarray(17);
      if (body.length > MAX_MSG) return this.dropApp(app, 1009, "message too big", true);
      app.send(body.slice().buffer);
    } else {
      this.dropApp(app, 1000, "closed by bridge", false);
    }
  }

  async setAllow(ws, frame) {
    const body = frame.subarray(17);
    if (frame.subarray(1, 17).some(byte => byte !== 0) || body.length % 16 !== 0 || body.length / 16 > MAX_ALLOW) {
      return ws.close(1002, "bad frame");
    }
    const allow = new Set();
    for (let i = 0; i < body.length; i += 16) allow.add(hex(body.subarray(i, i + 16)));
    if (this.allow?.size === allow.size && [...allow].every(peer => this.allow.has(peer))) return;
    try {
      await this.ctx.storage.put("allow", [...allow]);
    } catch {
      return ws.close(1011, "allow store failed");
    }
    this.allow = allow;
    for (const app of this.ctx.getWebSockets("app")) {
      const att = app.deserializeAttachment();
      if (att?.role === 1 && !att.dropped && !allow.has(att.peer)) {
        this.dropApp(app, 1008, "device revoked", true);
      }
    }
  }

  async webSocketClose(ws, code, reason) {
    this.closed(ws);
  }

  async webSocketError(ws) {
    this.closed(ws);
    try { ws.close(1011, "error"); } catch {}
  }

  closed(ws) {
    const att = ws.deserializeAttachment() || {};
    if (att.role === 0) {
      // 置き換えられた古い bridge の close は、今の bridge とアプリに影響させない。
      if (att.replaced || this.bridge(ws)) return;
      for (const a of this.ctx.getWebSockets("app")) this.dropApp(a, 1001, "bridge gone", false);
    } else if (!att.dropped) {
      this.sendClose(att.id);
      ws.serializeAttachment({ ...att, dropped: true });
    }
  }
}
