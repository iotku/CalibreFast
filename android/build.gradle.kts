// :shell is the web view, its messages with the page and the media session;
// :tv is the Fire TV app around it. See docs/FIRETV.md. The Android plugin
// compiles the Kotlin itself, for the Java version in compileOptions.
plugins {
    id("com.android.application") version "9.5.3" apply false
    id("com.android.library") version "9.5.3" apply false
}
