package kazuph.ikesu.decisions

import org.junit.Assert.assertEquals
import org.junit.Test

class KeyPanelTest {
    @Test
    fun closedShowsArc() = assertEquals("⌒", KeyPanel.handleLabel(false, 0))

    @Test
    fun openShowsArcAlone() {
        assertEquals("⌒", KeyPanel.handleLabel(true, 0))
        // Open, the waiting modifiers already show on their own keys.
        assertEquals("⌒", KeyPanel.handleLabel(true, KeyBytes.CTRL))
    }

    @Test
    fun closedListsWaitingModifiers() {
        assertEquals("⌒  CTRL", KeyPanel.handleLabel(false, KeyBytes.CTRL))
        assertEquals("⌒  CTRL ALT ⌘ ⇧", KeyPanel.handleLabel(false, KeyBytes.CTRL or KeyBytes.ALT or KeyBytes.SUPER or KeyBytes.SHIFT))
    }
}
