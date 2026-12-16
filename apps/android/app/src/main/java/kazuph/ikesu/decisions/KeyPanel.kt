package kazuph.ikesu.decisions

/** The handle above the one-row keyboard: a gentle chevron, wide and low like an umbrella, opens the other key rows
 *  (pointing up) and closes them (pointing down). The screen draws the chevron; this holds its size and the text. */
object KeyPanel {
    /** The chevron: wide and low, so it reads as a gentle slope rather than a caret ^. */
    const val CHEVRON_WIDTH_DP = 40f
    const val CHEVRON_HEIGHT_DP = 7f

    /** The text beside the chevron: while closed, the modifiers waiting for the next character (e.g. "CTRL ⇧").
     *  Open, they already show on their own keys, so nothing. */
    fun handleLabel(open: Boolean, mods: Int): String {
        if (open) return ""
        return listOfNotNull(
            "CTRL".takeIf { mods and KeyBytes.CTRL != 0 },
            "ALT".takeIf { mods and KeyBytes.ALT != 0 },
            "⌘".takeIf { mods and KeyBytes.SUPER != 0 },
            "⇧".takeIf { mods and KeyBytes.SHIFT != 0 },
        ).joinToString(" ")
    }
}
