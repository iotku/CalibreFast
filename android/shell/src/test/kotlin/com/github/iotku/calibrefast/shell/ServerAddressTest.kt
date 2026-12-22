package com.github.iotku.calibrefast.shell

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ServerAddressTest {
    private fun origin(typed: String, allowHttp: Boolean = false) = ServerAddress.parse(typed, allowHttp)?.origin

    @Test
    fun readsWhatPeopleType() {
        assertEquals("https://books.example.com", origin(" Books.Example.com "))
        assertEquals("https://books.example.com", origin("https://books.example.com:443/login?next=/"))
        assertEquals("https://books.example.com:8443", origin("books.example.com:8443/"))
        assertEquals("https://[fd00::1]:8080", origin("https://[fd00::1]:8080"))
    }

    @Test
    fun refusesTheRest() {
        for (bad in listOf("", "   ", "two words", "ftp://x.example", "javascript:alert(1)", "file:///etc/hosts",
            "https://", "https://books.example.com@evil.example", "https://x.example:99999")) {
            assertEquals(bad, null, origin(bad, allowHttp = true))
        }
    }

    @Test
    fun plainHttpOnlyWhereAllowed() {
        assertEquals(null, origin("http://192.168.0.5:8080"))
        assertEquals("http://192.168.0.5:8080", origin("http://192.168.0.5:8080", allowHttp = true))
    }

    @Test
    fun ownsOnlyItsPages() {
        val server = ServerAddress.parse("books.example.com", false)!!
        assertTrue(server.owns("https://books.example.com/read?uuid=1"))
        assertTrue(server.owns("https://BOOKS.example.com:443/"))
        for (other in listOf("http://books.example.com/", "https://books.example.com:8443/", "https://books.example.com.evil.example/",
            "https://books.example.com@evil.example/", "https://evil.example/books.example.com", "about:blank", "intent://x", null)) {
            assertFalse("$other", server.owns(other))
        }
    }
}
