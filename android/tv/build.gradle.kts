plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

// Releases are signed with a key kept outside the repository (docs/FIRETV.md).
val keystore = providers.environmentVariable("CF_ANDROID_KEYSTORE")

android {
    namespace = "com.github.iotku.calibrefast.tv"
    compileSdk = 36
    buildToolsVersion = "36.0.0"
    defaultConfig {
        applicationId = "com.github.iotku.calibrefast.tv"
        minSdk = 28 // Fire OS 7
        targetSdk = 36
        versionCode = 2
        versionName = "1.1" // web/shell.ts reads it
    }
    signingConfigs {
        if (keystore.isPresent) create("release") {
            storeFile = file(keystore.get())
            storePassword = providers.environmentVariable("CF_ANDROID_KEYSTORE_PASSWORD").orNull
            keyAlias = "calibrefast"
            keyPassword = storePassword
        }
    }
    buildTypes {
        // Beside a release build, not in its place; plain http:// and page debugging allowed.
        debug { applicationIdSuffix = ".debug" }
        release { signingConfig = signingConfigs.findByName("release") }
    }
    buildFeatures { buildConfig = true }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
}

kotlin { compilerOptions { jvmTarget = org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17 } }

dependencies { implementation(project(":shell")) }
