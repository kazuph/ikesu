package plugin

import (
	"errors"
	"fmt"
	"regexp"
)

// InvokeLink runs the first matching link handler. A plugin whose manifest
// cannot be read is skipped so it cannot block the others; its error is
// returned joined with the result.
func (e *Engine) InvokeLink(url string, context Context) (bool, error) {
	items, err := e.Store.List("")
	if err != nil {
		return false, err
	}
	var skipped []error
	for _, owner := range items {
		if !owner.Enabled {
			continue
		}
		manifest, _, err := ReadManifest(owner.ManifestPath, e.Store.Version)
		if err != nil {
			skipped = append(skipped, fmt.Errorf("plugin %s: %w", owner.ID, err))
			continue
		}
		for _, handler := range manifest.LinkHandlers {
			if !supported(effectivePlatforms(handler.Platforms, manifest.Platforms)) {
				continue
			}
			pattern, err := regexp.Compile(handler.Pattern)
			if err != nil {
				skipped = append(skipped, fmt.Errorf("plugin %s link handler %s: %w", owner.ID, handler.ID, err))
				continue
			}
			if !pattern.MatchString(url) {
				continue
			}
			copyContext := Context{}
			for key, value := range context {
				copyContext[key] = value
			}
			copyContext["invocation_source"] = "link_click"
			copyContext["clicked_url"] = url
			copyContext["link_handler_id"] = handler.ID
			_, _, err = e.Invoke(owner.ID, handler.Action, copyContext)
			return true, errors.Join(append(skipped, err)...)
		}
	}
	return false, errors.Join(skipped...)
}
