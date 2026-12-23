package com.github.iotku.calibrefast.shell

import android.annotation.SuppressLint
import android.content.Context
import android.net.http.SslError
import android.os.Handler
import android.os.Looper
import android.webkit.CookieManager
import android.webkit.RenderProcessGoneDetail
import android.webkit.SslErrorHandler
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebSettings
import android.webkit.WebStorage
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.webkit.JavaScriptReplyProxy
import androidx.webkit.Profile
import androidx.webkit.ProfileStore
import androidx.webkit.WebStorageCompat
import androidx.webkit.WebViewCompat
import androidx.webkit.WebViewFeature
import org.json.JSONException
import org.json.JSONObject

/** What the app around the web view does for it. */
interface ShellHost {
    /** Back on the home page. */
    fun exit()

    /** The page couldn't be shown; [reason] is for people. */
    fun failed(reason: String)

    /** The web view's process ended: it can't be used again. */
    fun crashed()

    /** A link off the server was followed: it isn't opened. */
    fun leftSite()

    /** Reading aloud started or stopped. */
    fun readingAloud(playing: Boolean)

    /** Who the page is signed in as. */
    fun signedIn(name: String)

    /** "Who's reading?" was chosen in the page's menu. */
    fun choosePerson()
}

/**
 * The web app in a web view, and its messages with the page (web/shell.ts has
 * the list). The page decides what everything does; this only carries it.
 *
 * Only the server's own pages are ever shown. The page's side of the messages
 * exists on that origin alone, and only its main frame is listened to, so a
 * book's chapter (a frame, without scripts) can't reach the app.
 *
 * [person] says whose login it is: each has a web view profile, with cookies
 * and storage of its own.
 */
@SuppressLint("SetJavaScriptEnabled")
class Shell(context: Context, private val server: ServerAddress, userAgent: String, person: Int, private val host: ShellHost) {
    val view = WebView(context).also {
        // Before anything else is done with it.
        if (keepsPeopleApart()) WebViewCompat.setProfile(it, profileName(person))
    }
    private val cookies = cookiesOf(person)

    private val main = Handler(Looper.getMainLooper())
    private val media = ReadAloudSession(context) { command, seconds ->
        tell(JSONObject().put("type", "media").put("command", command).put("seconds", seconds))
    }

    /** The page's end, once it has said it's ready (tv.ts). */
    private var page: JavaScriptReplyProxy? = null
    private var pressed = 0
    private var unanswered: Runnable? = null

    init {
        view.settings.apply {
            javaScriptEnabled = true
            domStorageEnabled = true
            allowFileAccess = false
            allowContentAccess = false
            mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
            // The page says how wide it is (tvWidth, server/sw.go), and is shown whole.
            useWideViewPort = true
            loadWithOverviewMode = true
            // Read aloud goes on to the next chapter, or resumes for Alexa, with no key pressed.
            mediaPlaybackRequiresUserGesture = false
            userAgentString = "$userAgentString $userAgent"
        }
        cookies.setAcceptThirdPartyCookies(view, false)
        view.webViewClient = Client()
        WebViewCompat.addWebMessageListener(view, "cfShell", setOf(server.origin)) { _, message, _, isMainFrame, reply ->
            if (isMainFrame) message.data?.let { heard(it, reply) }
        }
    }

    fun load(path: String = "/") = view.loadUrl(server.origin + path)

    /** Whether a book is open: these pages keep the screen on longer. */
    val inReader: Boolean
        get() = view.url?.removePrefix(server.origin)?.startsWith("/read") == true

    private fun heard(text: String, reply: JavaScriptReplyProxy) {
        val m = try {
            JSONObject(text)
        } catch (_: JSONException) {
            return
        }
        when (m.optString("type")) {
            "ready" -> {
                page = reply
                quiet() // whatever the page before was reading
            }
            "handled" -> if (m.optInt("id") == pressed) answered()
            "exit" -> host.exit()
            "me" -> host.signedIn(m.optString("name"))
            "people" -> host.choosePerson()
            "media" -> if (m.optString("state") == "none") quiet() else {
                val playing = m.optString("state") == "playing"
                media.show(m.optString("title"), m.optString("author"), playing)
                host.readingAloud(playing)
            }
        }
    }

    private fun quiet() {
        media.clear()
        host.readingAloud(false)
    }

    private fun tell(message: JSONObject): Boolean {
        val to = page ?: return false
        to.postMessage(message.toString())
        return true
    }

    private fun answered() {
        unanswered?.let(main::removeCallbacks)
        unanswered = null
    }

    /**
     * Sends a remote button (web/tv.ts names them) to the page. Back always
     * does something: the web view goes back at once if no page takes buttons
     * (it's loading, or a signed-out one, which has no tv.ts), and after a
     * while if the page is stuck. Not soon: a page that's only busy would
     * have closed its menu, and going back from the first page leaves the app.
     */
    fun press(button: String) {
        answered()
        val id = ++pressed
        val sent = tell(JSONObject().put("type", "button").put("button", button).put("id", id))
        if (button != "back") return
        if (!sent) return goBack()
        unanswered = Runnable(::goBack).also { main.postDelayed(it, BACK_WAIT_MS) }
    }

    private fun goBack() {
        unanswered = null
        if (view.canGoBack()) view.goBack() else host.exit()
    }

    /** The app left the screen: nothing goes on reading behind it. */
    fun pause() {
        tell(JSONObject().put("type", "media").put("command", "pause"))
        cookies.flush()
        view.onPause()
    }

    fun resume() = view.onResume()

    fun destroy() {
        answered()
        page = null
        media.release()
        view.destroy()
    }

    private inner class Client : WebViewClient() {
        override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
            if (!request.isForMainFrame || server.owns(request.url.toString())) return false
            host.leftSite()
            return true
        }

        override fun onPageStarted(view: WebView, url: String?, favicon: android.graphics.Bitmap?) {
            page = null // the one before; the new one says when it's ready
            // A form can lead away without shouldOverrideUrlLoading being asked.
            if (!server.owns(url) && url != "about:blank") {
                view.stopLoading()
                host.failed("That page isn't on your server.")
            }
        }

        override fun onReceivedError(view: WebView, request: WebResourceRequest, error: WebResourceError) {
            if (request.isForMainFrame) host.failed("The server can't be reached (${error.description}).")
        }

        override fun onReceivedSslError(view: WebView, handler: SslErrorHandler, error: SslError) {
            handler.cancel() // never go on
            if (server.owns(error.url)) host.failed("The server's certificate isn't trusted, so the connection isn't safe.")
        }

        override fun onRenderProcessGone(view: WebView, detail: RenderProcessGoneDetail): Boolean {
            page = null
            host.crashed()
            return true
        }
    }

    companion object {
        /** The oldest engine the web app works in (docs/FIRETV.md). */
        const val MIN_ENGINE = 114
        private const val BACK_WAIT_MS = 4000L

        /** The web view's Chrome version, or 0. */
        fun engine(): Int = WebView.getCurrentWebViewPackage()?.versionName?.substringBefore('.')?.toIntOrNull() ?: 0

        /** Whether two people can be signed in; without it there's only the web view's own profile. */
        fun keepsPeopleApart(): Boolean = WebViewFeature.isFeatureSupported(WebViewFeature.MULTI_PROFILE)

        private fun profileName(person: Int) = if (person == 0) Profile.DEFAULT_PROFILE_NAME else "person-$person"

        private fun cookiesOf(person: Int): CookieManager =
            if (keepsPeopleApart()) ProfileStore.getInstance().getOrCreateProfile(profileName(person)).cookieManager else CookieManager.getInstance()

        /** Deletes the person's login and all the pages kept, then calls [done]. No web view may be showing them. */
        fun forget(person: Int, done: () -> Unit) {
            val cookies = cookiesOf(person)
            val storage =
                if (keepsPeopleApart()) ProfileStore.getInstance().getOrCreateProfile(profileName(person)).webStorage else WebStorage.getInstance()
            cookies.removeAllCookies {
                cookies.flush()
                if (WebViewFeature.isFeatureSupported(WebViewFeature.DELETE_BROWSING_DATA)) {
                    WebStorageCompat.deleteBrowsingData(storage) { done() }
                } else {
                    storage.deleteAllData()
                    done()
                }
            }
        }

        fun supported(): Boolean = engine() >= MIN_ENGINE && WebViewFeature.isFeatureSupported(WebViewFeature.WEB_MESSAGE_LISTENER)
    }
}
