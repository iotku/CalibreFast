package com.github.iotku.calibrefast.tv

import android.app.Activity
import android.content.Context
import android.content.res.ColorStateList
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.text.InputType
import android.view.Gravity
import android.view.KeyEvent
import android.view.View
import android.view.WindowManager
import android.view.inputmethod.EditorInfo
import android.webkit.WebView
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import com.github.iotku.calibrefast.shell.People
import com.github.iotku.calibrefast.shell.ServerAddress
import com.github.iotku.calibrefast.shell.Shell
import com.github.iotku.calibrefast.shell.ShellHost

/** CalibreFast on a Fire TV: the web app, full screen, by remote. Shows the page, who's reading (WhosReading.kt), a form for the address, or what went wrong. */
class MainActivity : Activity(), ShellHost {
    private val main = Handler(Looper.getMainLooper())
    private val prefs by lazy { getSharedPreferences("server", Context.MODE_PRIVATE) }
    private val screenOff = Runnable { keepScreenOn(false) }
    private val people by lazy {
        // Written before going on: a wrong PIN counts even if the app is closed at once.
        People(prefs.getString("people", "")!!) { prefs.edit().putString("people", it).commit() }
    }
    private val whosReading by lazy { WhosReading(this, people, ::enter) }

    /** Whose login is used, and whether they were let in: false while the app asks who's reading. */
    private var person = 0
    private var entered = false
    private var leftAt = 0L

    /** Null while one of the app's own screens is up. */
    private var shell: Shell? = null
    private var aloud = false
    private var menuHeld = false

    /** What Back does on the app's own screens; null leaves the app. */
    private var back: (() -> Unit)? = null

    override fun onCreate(saved: Bundle?) {
        super.onCreate(saved)
        WebView.setWebContentsDebuggingEnabled(BuildConfig.DEBUG)
        if (people.ask) choosePeople() else enter(people.all.firstOrNull()?.id ?: 0)
    }

    private fun choosePeople() {
        close()
        entered = false
        whosReading.choose(person)
    }

    private fun enter(id: Int) {
        person = id
        entered = true
        open()
    }

    private fun savedAddress() = prefs.getString("address", null)?.let { ServerAddress.parse(it, BuildConfig.DEBUG) }

    private fun open() {
        close()
        whosReading.closed()
        back = null
        if (!Shell.supported()) {
            showMessage(getString(R.string.old_engine, Shell.engine(), Shell.MIN_ENGINE))
            return
        }
        val server = savedAddress() ?: return askAddress()
        shell = Shell(this, server, "CalibreFastTV/${BuildConfig.VERSION_NAME}", person, this).also {
            it.view.setBackgroundColor(getColor(R.color.page))
            setContentView(it.view)
            it.view.requestFocus()
            it.load()
        }
    }

    private fun close() {
        val old = shell ?: return
        shell = null
        readingAloud(false)
        setContentView(View(this)) // out of the window before it's destroyed
        old.destroy()
    }

    // ---- the page's side --------------------------------------------------

    /** Someone being added who didn't sign in goes back to the others. */
    override fun exit() {
        if (people.all.isEmpty() || people[person] != null) finish() else choosePerson()
    }

    override fun signedIn(name: String) = people.signedIn(person, name)

    override fun choosePerson() {
        main.post { if (shell != null) choosePeople() }
    }

    override fun failed(reason: String) = showLater(reason)

    override fun crashed() = showLater(getString(R.string.crashed))

    /** After the web view's callback has returned: it can't be destroyed inside one. */
    private fun showLater(message: String) {
        main.post { if (shell != null) showMessage(message) }
    }

    override fun leftSite() = Toast.makeText(this, R.string.left_site, Toast.LENGTH_LONG).show()

    override fun readingAloud(playing: Boolean) {
        aloud = playing
        stayOn()
    }

    // ---- the screen -------------------------------------------------------

    /** On while reading aloud, and for a while after a key in a book: a page takes longer to read than the screensaver waits. */
    private fun stayOn() {
        main.removeCallbacks(screenOff)
        val reading = shell?.inReader == true
        keepScreenOn(aloud || reading)
        if (!aloud && reading) main.postDelayed(screenOff, READING_MS)
    }

    private fun keepScreenOn(on: Boolean) {
        val flag = WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON
        if (on) window.addFlags(flag) else window.clearFlags(flag)
    }

    // ---- the remote -------------------------------------------------------

    /** Arrows and Select go to the web view as they are; the other buttons by message (web/tv.ts). */
    override fun dispatchKeyEvent(event: KeyEvent): Boolean {
        val down = event.action == KeyEvent.ACTION_DOWN
        if (down) stayOn()
        val to = shell
        if (to == null) {
            val digit = event.number
            val type = whosReading.digit
            if (type != null && digit in '0'..'9') {
                if (down && event.repeatCount == 0) type(digit)
                return true
            }
            val go = back
            if (event.keyCode != KeyEvent.KEYCODE_BACK || go == null) return super.dispatchKeyEvent(event)
            if (!down) go()
            return true
        }
        if (event.keyCode == KeyEvent.KEYCODE_MENU) {
            if (down && event.repeatCount == 0) menuHeld = false
            if (down && event.repeatCount == 1) {
                menuHeld = true
                close()
                askAddress()
            }
            if (!down && !menuHeld) to.press("menu")
            return true
        }
        val button = BUTTONS[event.keyCode] ?: return super.dispatchKeyEvent(event)
        val held = event.repeatCount > 0
        if (down && (!held || button == "rewind" || button == "forward")) to.press(button)
        return true
    }

    // ---- the app's own screens --------------------------------------------

    private fun askAddress() {
        val field = EditText(this).apply {
            hint = getString(R.string.address_hint)
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_URI
            imeOptions = EditorInfo.IME_ACTION_GO
            setText(prefs.getString("address", ""))
            setSelection(text.length)
        }
        val error = text("", 16f).apply { visibility = View.GONE }
        val connect = {
            val server = ServerAddress.parse(field.text.toString(), BuildConfig.DEBUG)
            if (server == null) {
                error.text = getString(R.string.bad_address)
                error.visibility = View.VISIBLE
            } else {
                prefs.edit().putString("address", server.origin).apply()
                open()
            }
        }
        field.setOnEditorActionListener { _, _, event ->
            if (event == null || event.action == KeyEvent.ACTION_DOWN) connect()
            true
        }
        show(text(getString(R.string.address_title), 28f), field, error, button(R.string.connect, connect), text(getString(R.string.address_about), 16f))
        if (savedAddress() != null) back = ::open // unchanged
        field.requestFocus()
    }

    private fun showMessage(message: String) {
        close()
        val retry = button(R.string.retry, ::open)
        val views = mutableListOf<View>(text(message, 22f), retry, button(R.string.change_address, ::askAddress))
        savedAddress()?.let { views.add(1, text(it.origin, 18f)) }
        show(*views.toTypedArray())
        retry.requestFocus()
    }

    fun text(s: String, size: Float) = TextView(this).apply {
        text = s
        textSize = size
        setTextColor(getColor(R.color.text))
    }

    fun button(label: Int, press: () -> Unit) = button(getString(label), press)

    fun button(label: String, press: () -> Unit) = Button(this).apply {
        text = label
        setOnClickListener { press() }
        // Which one Select presses has to show from across the room.
        backgroundTintList = whenFocused(R.color.accent, R.color.button)
        setTextColor(whenFocused(R.color.page, R.color.text))
    }

    private fun whenFocused(focused: Int, otherwise: Int) = ColorStateList(
        arrayOf(intArrayOf(android.R.attr.state_focused), intArrayOf()),
        intArrayOf(getColor(focused), getColor(otherwise)),
    )

    fun show(vararg views: View, back: (() -> Unit)? = null) {
        this.back = back
        val dp = resources.displayMetrics.density
        setContentView(LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((160 * dp).toInt(), (27 * dp).toInt(), (160 * dp).toInt(), (27 * dp).toInt())
            for (v in views) addView(v, LinearLayout.LayoutParams(-1, -2).apply { topMargin = (12 * dp).toInt() })
        })
    }

    // ---- the activity -----------------------------------------------------

    override fun onStart() {
        super.onStart()
        // Whoever is back after a while may be someone else.
        if (entered && people.ask && leftAt > 0 && SystemClock.elapsedRealtime() - leftAt > AWAY_MS) choosePeople()
        shell?.resume()
    }

    override fun onStop() {
        leftAt = SystemClock.elapsedRealtime()
        shell?.pause()
        super.onStop()
    }

    override fun onDestroy() {
        main.removeCallbacksAndMessages(null)
        close()
        super.onDestroy()
    }

    private companion object {
        const val READING_MS = 10 * 60_000L
        const val AWAY_MS = 5 * 60_000L

        val BUTTONS = mapOf(
            KeyEvent.KEYCODE_BACK to "back",
            KeyEvent.KEYCODE_MEDIA_PLAY_PAUSE to "play",
            KeyEvent.KEYCODE_MEDIA_PLAY to "play",
            KeyEvent.KEYCODE_MEDIA_PAUSE to "play",
            KeyEvent.KEYCODE_MEDIA_REWIND to "rewind",
            KeyEvent.KEYCODE_MEDIA_FAST_FORWARD to "forward",
        )
    }
}
