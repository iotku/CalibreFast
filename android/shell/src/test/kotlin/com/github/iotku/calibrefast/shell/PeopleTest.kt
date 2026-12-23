package com.github.iotku.calibrefast.shell

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class PeopleTest {
    private var saved = ""
    private fun people() = People(saved) { saved = it }

    @Test
    fun keepsPeopleBetweenRuns() {
        people().apply {
            assertEquals(0, freeId)
            signedIn(0, "sam")
            assertFalse(ask)
            assertEquals(1, freeId)
            signedIn(1, "Ana María\n2 x")
            assertTrue(ask)
            setPin(1, "0420")
        }
        val again = people()
        assertEquals(listOf("sam", "Ana María\n2 x"), again.all.map { it.name })
        assertFalse(saved.contains("0420"))
        assertTrue(again.unlock(1, "0420", 0))
        again.remove(0)
        assertEquals(0, people().freeId)
        assertTrue("one person with a PIN is still asked", people().ask)
    }

    @Test
    fun aPinGoesWithItsLogin() {
        val p = people()
        p.signedIn(0, "sam")
        p.setPin(0, "1234")
        p.signedIn(0, "sam")
        p.signedIn(0, "")
        assertTrue(p[0]?.pin != null)
        p.signedIn(0, "alex")
        assertNull(p[0]?.pin)
    }

    @Test
    fun wrongPinsWaitLongerEachTime() {
        people().apply {
            signedIn(0, "sam")
            setPin(0, "1234")
            repeat(Pin.FREE_TRIES) { assertFalse(unlock(0, "0000", 1000)) }
        }
        val p = people() // closing the app doesn't start the count again
        assertFalse("the right PIN waits too", p.unlock(0, "1234", 1000))
        assertEquals(Pin.FIRST_WAIT, p[0]!!.pin!!.wait(1000))
        assertFalse(p.unlock(0, "0000", 1000 + Pin.FIRST_WAIT))
        assertEquals(2 * Pin.FIRST_WAIT, p[0]!!.pin!!.wait(1000 + Pin.FIRST_WAIT))
        repeat(50) { p.unlock(0, "0000", p[0]!!.pin!!.waitUntil) }
        assertEquals(Pin.LONGEST_WAIT, p[0]!!.pin!!.wait(0))
        assertTrue(p.unlock(0, "1234", p[0]!!.pin!!.waitUntil))
        assertEquals(0, p[0]!!.pin!!.wrong)
    }

    @Test
    fun damagedLinesAreSkipped() {
        saved = "\nx y\n3\n4 kim"
        assertEquals(listOf(Person(4, "kim")), people().all)
    }
}
