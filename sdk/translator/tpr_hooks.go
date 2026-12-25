package translator

// RequestHooksActive reports whether a plugin sees, rewrites or replaces request
// bodies that the default registry translates. TPR's shortened request bodies are
// only for the built-in translators.
func RequestHooksActive() bool {
	defaultRegistry.mu.RLock()
	hooks := defaultRegistry.pluginHooksLocked()
	defaultRegistry.mu.RUnlock()
	return hasActiveRequestNormalizer(hooks) || hasActiveRequestTranslator(hooks)
}
