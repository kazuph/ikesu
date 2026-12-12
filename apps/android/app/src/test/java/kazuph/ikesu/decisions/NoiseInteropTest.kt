package kazuph.ikesu.decisions

import com.southernstorm.noise.protocol.HandshakeState
import com.southernstorm.noise.protocol.Noise
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okio.ByteString
import okio.ByteString.Companion.toByteString
import org.json.JSONObject
import org.junit.AfterClass
import org.junit.Assert.*
import org.junit.BeforeClass
import org.junit.Test
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit

/** The Android client talks to the same Go Noise responder as the PC over a local WebSocket. */
class NoiseInteropTest {
    companion object {
        private lateinit var peer: Process
        private lateinit var url: String
        private lateinit var bridgeKey: ByteArray

        @BeforeClass @JvmStatic fun startPeer() {
            peer = ProcessBuilder("go", "run", "./src/test/testdata/peer.go")
                .redirectError(ProcessBuilder.Redirect.INHERIT).start()
            val (addr, key) = checkNotNull(peer.inputStream.bufferedReader().readLine()).split(" ")
            url = "ws://$addr"
            bridgeKey = key.chunked(2).map { it.toInt(16).toByte() }.toByteArray()
        }

        @AfterClass @JvmStatic fun stopPeer() {
            if (::peer.isInitialized) {
                peer.outputStream.close()
                if (!peer.waitFor(3, TimeUnit.SECONDS)) peer.destroy()
            }
        }
    }

    @Test fun ikHandshakeAndTransportMatchTheBridge() {
        val messages = LinkedBlockingQueue<ByteArray>()
        val closes = LinkedBlockingQueue<Int>()
        val socket = RelayLink.client.newWebSocket(Request.Builder().url("$url/echo").build(), object : WebSocketListener() {
            override fun onMessage(webSocket: WebSocket, bytes: ByteString) { messages.add(bytes.toByteArray()) }
            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                webSocket.close(1000, null)
                closes.add(code)
            }
        })
        fun read() = checkNotNull(messages.poll(3, TimeUnit.SECONDS))
        try {
            val hs = HandshakeState("Noise_IK_25519_ChaChaPoly_BLAKE2b", HandshakeState.INITIATOR)
            val prologue = RelayMath.PROLOGUE.toByteArray() + ByteArray(32)
            hs.setPrologue(prologue, 0, prologue.size)
            hs.localKeyPair.generateKeyPair()
            hs.remotePublicKey.setPublicKey(bridgeKey, 0)
            hs.start()
            val buffer = ByteArray(65535)
            val length = hs.writeMessage(buffer, 0, ByteArray(0), 0, 0)
            assertTrue(socket.send(buffer.toByteString(0, length)))
            val reply = read()
            hs.readMessage(reply, 0, reply.size, buffer, 0)
            assertEquals(HandshakeState.SPLIT, hs.action)
            val myKey = ByteArray(32).also { hs.localKeyPair.getPublicKey(it, 0) }
            val hash = hs.handshakeHash.copyOf()
            val pair = hs.split()
            fun decrypt(): ByteArray {
                val back = read()
                return buffer.copyOf(pair.receiver.decryptWithAd(null, back, 0, buffer, 0, back.size))
            }
            assertArrayEquals(hash + myKey, decrypt())
            for (text in listOf("hello", "ペインの画面")) {
                val plain = text.toByteArray()
                val n = pair.sender.encryptWithAd(null, plain, 0, buffer, 0, plain.size)
                assertTrue(socket.send(buffer.toByteString(0, n)))
                assertArrayEquals(plain.reversedArray(), decrypt())
            }
            val plain = "tampered".toByteArray()
            val n = pair.sender.encryptWithAd(null, plain, 0, buffer, 0, plain.size)
            buffer[3] = (buffer[3].toInt() xor 1).toByte()
            assertTrue(socket.send(buffer.toByteString(0, n)))
            assertEquals(1008, closes.poll(3, TimeUnit.SECONDS))
        } finally { socket.cancel() }
    }

    private val events = LinkedBlockingQueue<String>()
    private fun connect(path: String): RelayLink {
        val dh = Noise.createDH("25519").apply { generateKeyPair() }
        val key = ByteArray(32).also { dh.getPrivateKey(it, 0) }
        return RelayLink("$url/$path", "test", NoiseSession(key, bridgeKey, ByteArray(32)), object : RelayLink.Listener {
            override fun onReady(link: RelayLink) { events.add("ready") }
            override fun onMessage(link: RelayLink, message: JSONObject) { events.add(message.getString("type")) }
            override fun onClosed(link: RelayLink, reason: String) { events.add(reason) }
        }, replyTimeoutMs = 500).also { it.start() }
    }
    private fun next() = checkNotNull(events.poll(3, TimeUnit.SECONDS))

    @Test fun bridgeRestartReportsLossOnceEvenBeforeHandshake() {
        val link = connect("restart")
        assertTrue(next().contains("1012"))
        assertTrue(link.closed && link.bridgeAway)
        link.close("second close")
        assertNull(events.poll(100, TimeUnit.MILLISECONDS))
    }

    @Test fun relayAloneCannotKeepHandshakePending() {
        val link = connect("silent")
        assertTrue(next().contains("handshake"))
        assertTrue(link.closed)
    }

    @Test fun lockedConnectionCanIdleButScreenOpenNeedsAReply() {
        val link = connect("idle")
        assertEquals("ready", next())
        assertNull(events.poll(700, TimeUnit.MILLISECONDS))
        assertTrue(link.send(JSONObject().put("type", "screen_open")))
        assertTrue(next().contains("screen_opened"))
        assertFalse(link.ready)
    }

    @Test fun answerErrorCannotCancelScreenDeadline() {
        val link = connect("answer-error")
        assertEquals("ready", next())
        assertTrue(link.send(JSONObject().put("type", "screen_open")))
        assertEquals("error", next())
        assertTrue(next().contains("screen_opened"))
    }

    @Test fun unlockedPcMustContinueSendingBeats() {
        val link = connect("operate")
        assertEquals("ready", next())
        assertTrue(link.send(JSONObject().put("type", "operate")))
        assertEquals("operate_ok", next())
        assertTrue(next().contains("beat"))
    }
}
