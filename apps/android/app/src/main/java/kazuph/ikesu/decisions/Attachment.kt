package kazuph.ikesu.decisions

import java.io.ByteArrayOutputStream
import java.io.InputStream

/** Like InputStream.readNBytes on Android 13+, also available on Android 12. */
internal fun InputStream.readAtMost(limit: Int): ByteArray {
    val out = ByteArrayOutputStream()
    val buffer = ByteArray(DEFAULT_BUFFER_SIZE)
    while (out.size() < limit) {
        val count = read(buffer, 0, minOf(buffer.size, limit - out.size()))
        if (count < 0) break
        out.write(buffer, 0, count)
    }
    return out.toByteArray()
}
