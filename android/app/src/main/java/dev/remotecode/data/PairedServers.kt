package dev.remotecode.data

internal data class PairedServers(val active: ServerConfig?, val inactive: List<ServerConfig>) {
    val all get() = listOfNotNull(active) + inactive

    /** The token stays the same when a server is paired through USB and HTTPS. */
    fun pair(incoming: ServerConfig): PairedServers {
        val publicRoute = isPublicUrl(incoming.url)
        val existing = find(incoming.token)
            ?: return activate(incoming.copy(publicUrl = if (publicRoute) incoming.url else ""))
        val paired = existing.copy(name = incoming.name.ifBlank { existing.name },
            composerCredential = incoming.composerCredential ?: existing.composerCredential)
        if (!publicRoute) return activate(paired.copy(url = incoming.url))
        return activate(paired.copy(publicUrl = incoming.url,
            accessId = incoming.accessId.ifBlank { existing.accessId },
            accessSecret = incoming.accessSecret.ifBlank { existing.accessSecret }))
    }

    fun select(token: String): PairedServers? = find(token)?.let(::activate)

    private fun find(token: String) = active?.takeIf { it.token == token } ?: inactive.firstOrNull { it.token == token }

    private fun activate(server: ServerConfig) = PairedServers(server, all.filterNot { it.token == server.token })

    fun forget(token: String): PairedServers? = inactive.filterNot { it.token == token }
        .takeIf { it.size != inactive.size }?.let { copy(inactive = it) }

    fun encodeInactive(): String? = inactive.takeIf { it.isNotEmpty() }?.let { AppJson.encodeToString(it) }

    companion object {
        fun restore(active: ServerConfig?, saved: String?): PairedServers {
            val inactive = saved?.decodeJsonOrNull<List<ServerConfig>>().orEmpty()
            return PairedServers(active, inactive.filter { it.url.isNotBlank() && it.token.isNotBlank() && it.token != active?.token }
                .distinctBy { it.token })
        }
    }
}

/** Pair links and stored preferences require the same fields. Only the link parser trims them. */
internal inline fun pairedServer(
    url: String?, token: String?, name: String?, accessId: String?, accessSecret: String?, publicUrl: String? = null,
    composer: (String) -> ComposerCredential?,
): ServerConfig? = if (url.isNullOrBlank() || token.isNullOrBlank()) null else
    ServerConfig(url, token, name.orEmpty(), accessId.orEmpty(), accessSecret.orEmpty(), publicUrl.orEmpty(), composer(url))
