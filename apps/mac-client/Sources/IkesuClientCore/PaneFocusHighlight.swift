/// Which side of Ikesu.app takes the keys: the terminal or the browser.
public enum PaneFocusSide: Equatable {
    case terminal
    case browser
    case none
}

/// Decides which side gets the focus border, so the user can tell before
/// typing (or pressing Ctrl+Tab) whether the keys go to the terminal or the browser.
public enum PaneFocusHighlightPolicy {
    /// - Parameters:
    ///   - responderSide: the side holding the window's first responder.
    ///   - browserVisible: whether the browser pane is open.
    ///   - windowIsKey: whether the window receives the keys at all.
    public static func highlighted(responderSide: PaneFocusSide, browserVisible: Bool, windowIsKey: Bool) -> PaneFocusSide {
        // With one pane on screen there is nothing to tell apart; when another
        // window takes the keys, neither side gets them.
        guard windowIsKey, browserVisible else { return .none }
        return responderSide
    }
}
