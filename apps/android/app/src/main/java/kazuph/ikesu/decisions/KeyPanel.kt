package kazuph.ikesu.decisions

/** The handle above the one-row keyboard: a gentle arc ⌒ (like an umbrella) opens the other key rows; the same arc
 *  turned upside down closes them. */
object KeyPanel {
    const val ARC = "⌒"

    /** The handle's text. While closed, the modifiers waiting for the next character follow the arc (e.g. "⌒  CTRL ⇧").
     *  Open, it is the arc alone; the screen turns it upside down. */
    fun handleLabel(open: Boolean, mods: Int): String {
        if (open) return ARC
        val waiting = listOfNotNull(
            "CTRL".takeIf { mods and KeyBytes.CTRL != 0 },
            "ALT".takeIf { mods and KeyBytes.ALT != 0 },
            "⌘".takeIf { mods and KeyBytes.SUPER != 0 },
            "⇧".takeIf { mods and KeyBytes.SHIFT != 0 },
        )
        return if (waiting.isEmpty()) ARC else "$ARC  " + waiting.joinToString(" ")
    }
}
