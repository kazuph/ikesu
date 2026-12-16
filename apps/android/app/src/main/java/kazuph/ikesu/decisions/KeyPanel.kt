package kazuph.ikesu.decisions

/** The handle above the one-row keyboard: ^ opens the other key rows, v closes them. */
object KeyPanel {
    /** The handle's text. While closed, the modifiers waiting for the next character follow the ^ (e.g. "^  CTRL ⇧"). */
    fun handleLabel(open: Boolean, mods: Int): String {
        if (open) return "v"
        val waiting = listOfNotNull(
            "CTRL".takeIf { mods and KeyBytes.CTRL != 0 },
            "ALT".takeIf { mods and KeyBytes.ALT != 0 },
            "⌘".takeIf { mods and KeyBytes.SUPER != 0 },
            "⇧".takeIf { mods and KeyBytes.SHIFT != 0 },
        )
        return if (waiting.isEmpty()) "^" else "^  " + waiting.joinToString(" ")
    }
}
