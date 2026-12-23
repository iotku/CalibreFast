package com.github.iotku.calibrefast.shell

import java.net.URLDecoder
import java.net.URLEncoder
import java.security.MessageDigest
import java.security.SecureRandom
import java.util.Base64
import javax.crypto.SecretKeyFactory
import javax.crypto.spec.PBEKeySpec

/**
 * Someone who reads on this TV. [id] names their web view profile, which holds
 * their login; 0 is the web view's own, where the app's only login used to be.
 */
data class Person(val id: Int, val name: String, val pin: Pin? = null)

/**
 * Four digits asked before someone's login is used. It keeps out whoever
 * picks up the remote, not someone who can read the app's files: those hold
 * the login itself.
 */
data class Pin(val salt: String, val hash: String, val wrong: Int = 0, val waitUntil: Long = 0) {

    fun matches(typed: String) = MessageDigest.isEqual(hash.toByteArray(), digest(typed, salt).toByteArray())

    /** Milliseconds until another try is taken. Never more than the longest wait, should the clock have been set back. */
    fun wait(now: Long) = (waitUntil - now).coerceIn(0, LONGEST_WAIT)

    fun afterWrong(now: Long): Pin {
        val n = wrong + 1
        val wait = if (n < FREE_TRIES) 0 else (FIRST_WAIT shl (n - FREE_TRIES).coerceAtMost(10)).coerceAtMost(LONGEST_WAIT)
        return copy(wrong = n, waitUntil = now + wait)
    }

    companion object {
        const val LENGTH = 4
        const val FREE_TRIES = 5
        const val FIRST_WAIT = 30_000L
        const val LONGEST_WAIT = 15 * 60_000L

        fun of(digits: String): Pin {
            val salt = Base64.getEncoder().encodeToString(ByteArray(16).also(SecureRandom()::nextBytes))
            return Pin(salt, digest(digits, salt))
        }

        private fun digest(digits: String, salt: String): String {
            val spec = PBEKeySpec(digits.toCharArray(), Base64.getDecoder().decode(salt), 10_000, 256)
            return Base64.getEncoder().encodeToString(SecretKeyFactory.getInstance("PBKDF2WithHmacSHA256").generateSecret(spec).encoded)
        }
    }
}

/** The people on this TV, kept as text by [save]: a line each. */
class People(saved: String, private val save: (String) -> Unit) {
    var all: List<Person> = saved.lines().mapNotNull(::read)
        private set

    operator fun get(id: Int) = all.find { it.id == id }

    /** Whether to ask who's reading: there's a choice, or a PIN to type. */
    val ask get() = all.size > 1 || all.any { it.pin != null }

    /** For someone new: they're on the list once they have signed in ([signedIn]). */
    val freeId get() = generateSequence(0) { it + 1 }.first { get(it) == null }

    /** The page says who is signed in. A PIN goes with the login it was set for. */
    fun signedIn(id: Int, name: String) {
        val known = get(id)
        if (name.isBlank() || known?.name == name) return
        put(Person(id, name.take(64)))
    }

    fun setPin(id: Int, digits: String?) {
        get(id)?.let { put(it.copy(pin = digits?.let(Pin::of))) }
    }

    fun remove(id: Int) = keep(all.filter { it.id != id })

    /** Whether [typed] is the person's PIN. Wrong tries are counted, and saved, before this answers. */
    fun unlock(id: Int, typed: String, now: Long): Boolean {
        val person = get(id) ?: return false
        val pin = person.pin ?: return true
        if (pin.wait(now) > 0) return false
        val right = pin.matches(typed)
        val after = if (right) pin.copy(wrong = 0, waitUntil = 0) else pin.afterWrong(now)
        if (after != pin) put(person.copy(pin = after))
        return right
    }

    private fun put(p: Person) = keep(if (get(p.id) == null) all + p else all.map { if (it.id == p.id) p else it })

    private fun keep(people: List<Person>) {
        all = people
        save(people.joinToString("\n", transform = ::write))
    }

    private fun write(p: Person) = listOfNotNull(
        p.id, URLEncoder.encode(p.name, "UTF-8"), p.pin?.salt, p.pin?.hash, p.pin?.wrong, p.pin?.waitUntil,
    ).joinToString(" ")

    private fun read(line: String): Person? {
        val f = line.split(" ")
        val id = f[0].toIntOrNull() ?: return null
        val name = f.getOrNull(1) ?: return null
        val pin = if (f.size < 6) null else Pin(f[2], f[3], f[4].toIntOrNull() ?: 0, f[5].toLongOrNull() ?: 0)
        return Person(id, URLDecoder.decode(name, "UTF-8"), pin)
    }
}
