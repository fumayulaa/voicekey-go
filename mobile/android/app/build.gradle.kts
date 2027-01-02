plugins {
    id("com.android.application")
}

android {
    namespace = "com.voicekey.android"
    compileSdk = 36

    defaultConfig {
        applicationId = "com.voicekey.android"
        minSdk = 28
        targetSdk = 36
        versionCode = 1
        versionName = "1.0.8-alpha"

        ndk {
            abiFilters += "arm64-v8a"
        }
    }

    buildFeatures {
        aidl = true
        buildConfig = true
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    packaging {
        jniLibs {
            // Keep 16KB-aligned libvkcore.so uncompressed for Android 15/16 page-size compliance.
            useLegacyPackaging = false
        }
    }

    buildTypes {
        release {
            isMinifyEnabled = false
        }
    }
}

dependencies {
    testImplementation("junit:junit:4.13.2")
    testImplementation("org.json:json:20240303")
}
