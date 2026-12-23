// :shell is the web view, its messages with the page and the media session;
// :tv is the Fire TV app around it. See docs/FIRETV.md. The Android plugin
// compiles the Kotlin itself, for the Java version in compileOptions; the
// classpath line picks a newer compiler than the one it brings.
buildscript {
    dependencies { classpath("org.jetbrains.kotlin:kotlin-gradle-plugin:2.5.0") }
}
plugins {
    id("com.android.application") version "9.5.3" apply false
    id("com.android.library") version "9.5.3" apply false
}
