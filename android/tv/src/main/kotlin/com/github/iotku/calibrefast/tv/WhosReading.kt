package com.github.iotku.calibrefast.tv

import android.graphics.drawable.GradientDrawable
import android.text.TextUtils
import android.view.Gravity
import android.view.View
import android.widget.Button
import android.widget.GridLayout
import android.widget.HorizontalScrollView
import android.widget.LinearLayout
import android.widget.TextView
import com.github.iotku.calibrefast.shell.People
import com.github.iotku.calibrefast.shell.Person
import com.github.iotku.calibrefast.shell.Pin
import com.github.iotku.calibrefast.shell.Shell

/** "Who's reading?": choosing a person, their PINs, adding and removing them. */
class WhosReading(private val app: MainActivity, private val people: People, private val enter: (Int) -> Unit) {
    private val dp = app.resources.displayMetrics.density
    private fun px(n: Int) = (n * dp).toInt()

    /** Takes a digit from a remote or keyboard that has them, while a PIN is asked. */
    var digit: ((Char) -> Unit)? = null
        private set

    fun choose(last: Int? = null) {
        val tiles = people.all.map { p -> tile(p.name, initial(p.name), p.pin != null) { ifAllowed(p) { enter(p.id) } } }.toMutableList()
        if (Shell.keepsPeopleApart()) tiles += tile(app.getString(R.string.add_person), "+", false) { enter(people.freeId) }
        show(app.text(app.getString(R.string.whos_reading), 32f), row(tiles), app.button(R.string.manage_people, ::manage), back = null)
        tiles.getOrNull(people.all.indexOfFirst { it.id == last }.coerceAtLeast(0))?.requestFocus()
    }

    private fun manage() {
        val tiles = people.all.map { p -> tile(p.name, initial(p.name), p.pin != null) { ifAllowed(p) { options(p.id) } } }
        show(app.text(app.getString(R.string.manage_title), 32f), row(tiles), app.button(R.string.done) { choose() }) { choose() }
        tiles.firstOrNull()?.requestFocus()
    }

    private fun options(id: Int) {
        val p = people[id] ?: return choose()
        val first = app.button(if (p.pin == null) R.string.add_pin else R.string.change_pin) { newPin(id) }
        val views = mutableListOf<View>(app.text(p.name, 32f), first)
        if (p.pin != null) {
            views += app.button(R.string.remove_pin) {
                people.setPin(id, null)
                options(id)
            }
        }
        views += app.button(R.string.remove_person) {
            confirm(app.getString(R.string.remove_about, p.name), R.string.remove_person, { options(id) }) {
                Shell.forget(id) {
                    people.remove(id)
                    if (people.all.isEmpty()) enter(0) else choose()
                }
            }
        }
        views += app.button(R.string.done) { choose() }
        show(*views.toTypedArray()) { manage() }
        first.requestFocus()
    }

    // ---- PINs ---------------------------------------------------------------

    private fun ifAllowed(p: Person, go: () -> Unit) {
        if (people[p.id]?.pin == null) return go()
        askPin(app.getString(R.string.pin_for, p.name), waitText(p.id), forgot = { forgot(p) }, back = { choose(p.id) }) { typed ->
            if (people.unlock(p.id, typed, System.currentTimeMillis())) {
                go()
                null
            } else {
                waitText(p.id) ?: app.getString(R.string.wrong_pin)
            }
        }
    }

    private fun waitText(id: Int): String? {
        val wait = people[id]?.pin?.wait(System.currentTimeMillis()) ?: 0
        if (wait <= 0) return null
        val seconds = ((wait + 999) / 1000).toInt()
        return if (seconds < 60) app.getString(R.string.pin_wait_seconds, seconds) else app.getString(R.string.pin_wait_minutes, (seconds + 59) / 60)
    }

    private fun newPin(id: Int, problem: String? = null) {
        askPin(app.getString(R.string.new_pin), problem, back = { options(id) }) { first ->
            askPin(app.getString(R.string.repeat_pin), null, back = { options(id) }) { second ->
                if (first == second) {
                    people.setPin(id, first)
                    options(id)
                } else {
                    newPin(id, app.getString(R.string.pins_differ))
                }
                null
            }
            null
        }
    }

    /** Signing in again proves who they are, on their own phone. */
    private fun forgot(p: Person) = confirm(app.getString(R.string.forgot_about, p.name), R.string.sign_in_again, { choose(p.id) }) {
        Shell.forget(p.id) {
            people.setPin(p.id, null)
            enter(p.id)
        }
    }

    /** [done] gets the four digits, and returns what's wrong with them, or null if it went on to another screen. */
    private fun askPin(title: String, problem: String?, forgot: (() -> Unit)? = null, back: () -> Unit, done: (String) -> String?) {
        var typed = ""
        val dots = app.text("", 40f).apply { gravity = Gravity.CENTER }
        val note = app.text(problem ?: "", 18f).apply { gravity = Gravity.CENTER }
        val draw = { dots.text = "●".repeat(typed.length) + "○".repeat(Pin.LENGTH - typed.length) }
        val press = { d: Char ->
            typed += d
            note.text = ""
            if (typed.length == Pin.LENGTH) {
                val answer = typed
                typed = ""
                done(answer)?.let { note.text = it }
            }
            draw()
        }
        val erase = {
            typed = typed.dropLast(1)
            draw()
        }
        val pad = GridLayout(app).apply { columnCount = 3 }
        val keys = "123456789".map { d -> app.button(d.toString()) { press(d) } } +
            listOf(app.button(R.string.cancel, back), app.button("0") { press('0') }, app.button(R.string.erase, erase))
        for (k in keys) pad.addView(k, GridLayout.LayoutParams().apply { width = px(110); height = px(56) })
        draw()
        val views = mutableListOf<View>(app.text(title, 28f).apply { gravity = Gravity.CENTER }, dots, note, centered(pad))
        forgot?.let { views += centered(app.button(R.string.forgot_pin, it)) }
        show(*views.toTypedArray(), back = back)
        digit = press
        keys[4].requestFocus() // 5: the fewest presses to the others
    }

    private fun confirm(about: String, action: Int, back: () -> Unit, go: () -> Unit) {
        val cancel = app.button(R.string.cancel, back)
        val yes = app.button(action) {
            app.show(app.text(app.getString(R.string.one_moment), 22f)) // until the login is gone
            go()
        }
        show(app.text(about, 22f), cancel, yes, back = back)
        cancel.requestFocus()
    }

    // ---- views --------------------------------------------------------------

    private fun show(vararg views: View, back: (() -> Unit)?) {
        digit = null
        app.show(*views, back = back)
    }

    fun closed() {
        digit = null
    }

    private fun initial(name: String) = String(Character.toChars(name.codePointAt(0))).uppercase()

    private fun centered(v: View) = LinearLayout(app).apply {
        gravity = Gravity.CENTER
        addView(v)
    }

    private fun row(tiles: List<View>) = HorizontalScrollView(app).apply {
        isHorizontalScrollBarEnabled = false
        clipToPadding = false
        addView(LinearLayout(app).apply {
            clipChildren = false
            setPadding(px(8), px(12), px(8), px(12))
            for (t in tiles) addView(t, LinearLayout.LayoutParams(px(140), -2).apply { marginEnd = px(16) })
        })
    }

    private fun tile(name: String, mark: String, locked: Boolean, press: () -> Unit) = LinearLayout(app).apply {
        orientation = LinearLayout.VERTICAL
        gravity = Gravity.CENTER_HORIZONTAL
        isFocusable = true
        defaultFocusHighlightEnabled = false // the circle shows it
        contentDescription = if (locked) app.getString(R.string.has_pin, name) else name
        setPadding(px(6), px(6), px(6), px(6))
        val circle = GradientDrawable().apply { shape = GradientDrawable.OVAL }
        val face = app.text(mark, 44f).apply {
            gravity = Gravity.CENTER
            background = circle
        }
        val label = app.text(if (locked) "$name 🔒" else name, 18f).apply {
            gravity = Gravity.CENTER
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.MIDDLE // the lock stays
        }
        addView(face, LinearLayout.LayoutParams(px(104), px(104)))
        addView(label, LinearLayout.LayoutParams(-1, -2).apply { topMargin = px(8) })
        val paint = { on: Boolean ->
            circle.setColor(app.getColor(if (on) R.color.accent else R.color.button))
            face.setTextColor(app.getColor(if (on) R.color.page else R.color.text))
            label.setTextColor(app.getColor(if (on) R.color.accent else R.color.text))
        }
        paint(false)
        setOnFocusChangeListener { _, on -> paint(on) }
        setOnClickListener { press() }
    }
}
