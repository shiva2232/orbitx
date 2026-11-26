plugins {
    id("com.android.application")
}

android {
    namespace = "com.shiva2232.orbitx.headless"
    compileSdk = 36

    defaultConfig {
        applicationId = "com.shiva2232.orbitx.headless"
        minSdk = 19
        targetSdk = 28
        versionCode = 1
        versionName = "1.0"
        ndk {
            abiFilters += "armeabi-v7a"
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

}

val buildLegacyVpnEngine by tasks.registering(org.gradle.api.tasks.Exec::class) {
    description = "Build the Android 4.4 ARMv7 VPN engine"
    group = "build"
    val scriptFile = file("$projectDir/../../wireguard-go/build.android-headless.ps1")
    workingDir = file("$projectDir/../../wireguard-go")
    if (System.getProperty("os.name").lowercase().contains("windows")) {
        commandLine("powershell", "-ExecutionPolicy", "Bypass", "-File", scriptFile.absolutePath)
    } else {
        commandLine("bash", scriptFile.absolutePath)
    }
}

tasks.named("preBuild") {
    dependsOn(buildLegacyVpnEngine)
}

kotlin {
    compilerOptions {
        jvmTarget = org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17
    }
}
