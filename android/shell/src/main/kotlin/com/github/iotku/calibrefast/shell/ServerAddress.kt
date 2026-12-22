package com.github.iotku.calibrefast.shell

import java.net.URI

/** The server the app shows: an origin such as https://books.example.com, and nothing after it. */
class ServerAddress private constructor(val origin: String) {

    /** Whether [url] is one of the server's own pages. */
    fun owns(url: String?): Boolean = url != null && originOf(url) == origin

    override fun toString() = origin

    companion object {
        /**
         * Reads a typed address: https:// unless it says otherwise; a path is dropped.
         * Null if it isn't one, or is http:// and [allowHttp] is false.
         */
        fun parse(typed: String, allowHttp: Boolean): ServerAddress? {
            val text = typed.trim()
            val origin = originOf(if ("://" in text) text else "https://$text") ?: return null
            if (origin.startsWith("http://") && !allowHttp) return null
            return ServerAddress(origin)
        }

        private fun originOf(url: String): String? {
            val u = try {
                URI(url)
            } catch (_: Exception) {
                return null
            }
            val scheme = u.scheme?.lowercase()
            val standard = when (scheme) {
                "https" -> 443
                "http" -> 80
                else -> return null
            }
            val host = u.host?.lowercase()
            // A name before an @ is how a link pretends to be another site.
            if (host.isNullOrEmpty() || u.rawUserInfo != null || u.port > 65535) return null
            return "$scheme://$host" + if (u.port == -1 || u.port == standard) "" else ":${u.port}"
        }
    }
}
