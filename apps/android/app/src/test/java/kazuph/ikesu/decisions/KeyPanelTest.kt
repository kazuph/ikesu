package kazuph.ikesu.decisions

import org.junit.Assert.assertEquals
import org.junit.Test

class KeyPanelTest {
    @Test
    fun closedShowsCaret() = assertEquals("^", KeyPanel.handleLabel(false, 0))

    @Test
    fun openShowsCloseMark() {
        assertEquals("v", KeyPanel.handleLabel(true, 0))
        // Open, the waiting modifiers already show on their own keys.
        assertEquals("v", KeyPanel.handleLabel(true, KeyBytes.CTRL))
    }

    @Test
    fun closedListsWaitingModifiers() {
        assertEquals("^  CTRL", KeyPanel.handleLabel(false, KeyBytes.CTRL))
        assertEquals("^  CTRL ALT ⌘ ⇧", KeyPanel.handleLabel(false, KeyBytes.CTRL or KeyBytes.ALT or KeyBytes.SUPER or KeyBytes.SHIFT))
    }
}
