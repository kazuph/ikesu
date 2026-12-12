package kazuph.ikesu.decisions

import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okio.ByteString
import okio.ByteString.Companion.toByteString
import org.json.JSONObject
import java.util.concurrent.Executors
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.ScheduledThreadPoolExecutor
import java.util.concurrent.TimeUnit

/** One WebSocket through the relay to a bridge, carrying a Noise IK session (PROTOCOL 2–3).
 *  Callbacks run on OkHttp's thread; the owner moves them to the main thread. */
class RelayLink(
    private val url: String,
    private val tag: String,
    private val session: NoiseSession,
    private val listener: Listener,
    private val replyTimeoutMs: Long = 20_000L,
) {
    interface Listener {
        fun onReady(link: RelayLink)
        fun onMessage(link: RelayLink, message: JSONObject)
        fun onClosed(link: RelayLink, reason: String)
    }

    @Volatile private var socket: WebSocket? = null
    @Volatile var closed = false; private set
    /** The relay closed us because the bridge was away or restarting (1001, 1012, 1013): retry soon, it may be back. */
    @Volatile var bridgeAway = false; private set
    val handshakeHash: ByteArray get() = session.handshakeHash
    val ready: Boolean get() = session.ready && !closed
    private val lock = Any()
    /** One thread seals and sends in order (Noise nonces must arrive in order) and paces large messages. */
    private val sender = Executors.newSingleThreadExecutor()

    // A relay can still pong while the PC is unreachable. Only a reply from
    // the PC satisfies these deadlines. A locked, idle link needs no beats.
    private val deadlines = mutableMapOf<String, ScheduledFuture<*>>()

    private fun expect(reply: String, delayMs: Long = replyTimeoutMs) = synchronized(lock) {
        if (closed) return@synchronized
        lateinit var task: ScheduledFuture<*>
        task = timer.schedule({
            synchronized(lock) {
                if (deadlines[reply] === task) close("PC の応答がありません（$reply）")
            }
        }, delayMs, TimeUnit.MILLISECONDS)
        deadlines.put(reply, task)?.cancel(false)
    }

    private fun received(type: String) {
        deadlines.remove(type)?.cancel(false)
        when (type) {
            "operate_ok", "beat" -> expect("beat")
            "operate_expired" -> {
                deadlines.remove("beat")?.cancel(false)
                deadlines.remove("screen_opened")?.cancel(false)
            }
            "error" -> {
                deadlines.remove("operate_ok")?.cancel(false)
                deadlines.remove("screen_opened")?.cancel(false)
            }
        }
    }

    fun start() {
        val request = Request.Builder().url(url).header("Authorization", "IKESU-RELAY $tag").build()
        expect("relay", 30_000L)
        socket = client.newWebSocket(request, object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                synchronized(lock) {
                    if (closed) { webSocket.cancel(); return }
                    socket = webSocket
                    received("relay")
                    expect("handshake")
                    if (!webSocket.send(session.first().toByteString())) close("PC に接続できませんでした")
                }
            }
            override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
                // One Noise message is at most 65,535 bytes (PROTOCOL 3): a larger frame is not ours, so it is not copied.
                if (bytes.size > MAX_FRAME) { close("通信を読めませんでした: 大きすぎる1通"); return }
                try {
                    synchronized(lock) {
                        if (closed) return
                        if (!session.ready) {
                            session.finish(bytes.toByteArray())
                            received("handshake")
                            listener.onReady(this@RelayLink)
                            return
                        }
                        val text = session.open(bytes.toByteArray()) ?: return
                        val message = JSONObject(text)
                        val type = message.optString("type")
                        if (type != "error" || !message.has("sequence")) received(type)
                        listener.onMessage(this@RelayLink, message)
                    }
                } catch (error: Exception) {
                    // A message that fails to decrypt or parse ends the session (PROTOCOL 3).
                    close("通信を読めませんでした: ${error.javaClass.simpleName}")
                }
            }
            override fun onMessage(webSocket: WebSocket, text: String) { close("中継から文字の1通が届きました") }
            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                finish(if (response?.code == 401) "中継に入れませんでした（PC との登録を確かめてください）" else "中継につながりません: ${t.message ?: t.javaClass.simpleName}")
            }
            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                // Acknowledge the remote close. Waiting for onClosed first can stall forever.
                finish("接続が閉じました（$code）", code)
                webSocket.close(1000, null)
            }
            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                finish("接続が閉じました（$code）", code)
            }
        })
    }

    /** Queues one message. Large ones (answers with photos) go out at about 3 MB a second, under the relay's
     *  4 MB-a-second limit per app, and never pile more than 1 MB into OkHttp's queue. */
    fun send(message: JSONObject): Boolean {
        val target = socket ?: return false
        if (!ready) return false
        val text = message.toString()
        val type = message.optString("type")
        return try {
            sender.execute {
                try {
                    val parts = synchronized(lock) { session.seal(text) }
                    for ((index, part) in parts.withIndex()) {
                        val queuedAt = System.nanoTime()
                        while (!closed && target.queueSize() > QUEUE_LIMIT) {
                            if (System.nanoTime() - queuedAt >= TimeUnit.MILLISECONDS.toNanos(replyTimeoutMs)) {
                                close("送信が進みません")
                                return@execute
                            }
                            Thread.sleep(10)
                        }
                        // A large attachment ahead of this request can take longer than a reply timeout.
                        if (index == 0) when (type) {
                            "operate" -> expect("operate_ok")
                            "screen_open" -> expect("screen_opened")
                        }
                        if (closed) return@execute
                        if (!target.send(part.toByteString())) {
                            close("送信できませんでした")
                            return@execute
                        }
                        if (parts.size > 1) Thread.sleep(part.size * 1000L / PACE_BYTES_PER_SECOND)
                    }
                } catch (_: InterruptedException) {
                } catch (_: Exception) { close("つなぎ直しが必要です") }
            }
            true
        } catch (_: RejectedExecutionException) { false }
    }

    fun close(reason: String) {
        if (finish(reason)) socket?.cancel()
    }

    private fun finish(reason: String, code: Int? = null): Boolean {
        synchronized(lock) {
            if (closed) return false
            bridgeAway = code == 1001 || code == 1012 || code == 1013
            closed = true
            deadlines.values.forEach { it.cancel(false) }
            deadlines.clear()
        }
        sender.shutdownNow()
        listener.onClosed(this, reason)
        return true
    }

    companion object {
        private val timer = ScheduledThreadPoolExecutor(1).apply { removeOnCancelPolicy = true }
        const val MAX_FRAME = 65_535
        private const val PACE_BYTES_PER_SECOND = 3_000_000L
        private const val QUEUE_LIMIT = 1024L * 1024L
        val client: OkHttpClient = OkHttpClient.Builder().pingInterval(45, TimeUnit.SECONDS)
            .connectTimeout(30, TimeUnit.SECONDS).readTimeout(0, TimeUnit.MILLISECONDS)
            .writeTimeout(60, TimeUnit.SECONDS).followRedirects(false).followSslRedirects(false).build()

        fun appUrl(machine: Machine) = "${machine.relay.trimEnd('/')}/v1/app/${machine.room}/${machine.device}"
        fun pairUrl(code: PairingCode) = "${code.relay.trimEnd('/')}/v1/pair/${code.room}/${code.pairing}/${code.exp}"
    }
}
