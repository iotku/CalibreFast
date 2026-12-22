package com.github.iotku.calibrefast.shell

import android.content.Context
import android.media.MediaMetadata
import android.media.session.MediaSession
import android.media.session.PlaybackState
import android.os.SystemClock

/**
 * What the page is reading aloud, as Android sees it: Alexa's "pause",
 * "resume", "next" and "rewind 30 seconds" arrive here and go to the page,
 * which does the work. A web view has no media session of its own.
 *
 * The page counts in sentences, not seconds. So the position is a clock that
 * starts an hour in, with room to rewind, and a seek becomes a number of
 * seconds from here.
 */
class ReadAloudSession(context: Context, private val send: (command: String, seconds: Long) -> Unit) {
    private val session = MediaSession(context, "CalibreFast")
    private var playing = false
    private var position = START
    private var since = 0L

    init {
        session.setCallback(object : MediaSession.Callback() {
            override fun onPlay() = send("play", 0)
            override fun onPause() = send("pause", 0)
            override fun onStop() = send("pause", 0)
            override fun onSkipToNext() = send("next", 0)
            override fun onSkipToPrevious() = send("previous", 0)
            override fun onFastForward() = send("next", 0)
            override fun onRewind() = send("previous", 0)
            override fun onSeekTo(pos: Long) {
                val by = pos - now()
                position = pos
                since = SystemClock.elapsedRealtime()
                publish()
                send("seek", by / 1000)
            }
        })
    }

    private fun now() = position + if (playing) SystemClock.elapsedRealtime() - since else 0

    /** Title and author are the book's own words: shown as text, nothing more. */
    fun show(title: String, author: String, playing: Boolean) {
        position = now()
        since = SystemClock.elapsedRealtime()
        this.playing = playing
        session.setMetadata(
            MediaMetadata.Builder()
                .putString(MediaMetadata.METADATA_KEY_TITLE, title.take(MAX_TEXT))
                .putString(MediaMetadata.METADATA_KEY_ARTIST, author.take(MAX_TEXT))
                .build(),
        )
        publish()
        session.isActive = true
    }

    private fun publish() {
        val state = if (playing) PlaybackState.STATE_PLAYING else PlaybackState.STATE_PAUSED
        session.setPlaybackState(
            PlaybackState.Builder().setActions(ACTIONS).setState(state, position, if (playing) 1f else 0f, since).build(),
        )
    }

    /** Read aloud was closed. */
    fun clear() {
        if (!session.isActive) return
        playing = false
        position = START
        session.setPlaybackState(PlaybackState.Builder().setState(PlaybackState.STATE_NONE, 0, 0f).build())
        session.setMetadata(null)
        session.isActive = false
    }

    fun release() = session.release()

    private companion object {
        const val START = 3_600_000L
        const val MAX_TEXT = 300
        const val ACTIONS = PlaybackState.ACTION_PLAY or PlaybackState.ACTION_PAUSE or PlaybackState.ACTION_PLAY_PAUSE or
            PlaybackState.ACTION_STOP or PlaybackState.ACTION_SKIP_TO_NEXT or PlaybackState.ACTION_SKIP_TO_PREVIOUS or
            PlaybackState.ACTION_FAST_FORWARD or PlaybackState.ACTION_REWIND or PlaybackState.ACTION_SEEK_TO
    }
}
