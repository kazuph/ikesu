package kazuph.ikesu.decisions

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Test

class AttachmentTest {
    @Test fun readsShortAndOversizedAttachmentsWithoutReadingPastLimit() {
        val bytes = ByteArray(10_000) { it.toByte() }
        assertArrayEquals(bytes, bytes.inputStream().readAtMost(10_001))
        val stream = bytes.inputStream()
        assertArrayEquals(bytes.copyOf(9_000), stream.readAtMost(9_000))
        assertEquals(1_000, stream.available())
    }
}
