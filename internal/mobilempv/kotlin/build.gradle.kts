// The Kotlin of the native module mobilempv: an Android library that packages
// prebuilt LGPL-2.1+ libmpv.so per ABI (with SHA-256 verification and 16 KB
// page alignment), builds the tiny JNI Surface global-ref bridge, and hosts
// the zero-copy SurfaceView video surface.
import java.io.File
import java.net.URI
import java.nio.file.Files
import java.nio.file.StandardCopyOption
import java.security.MessageDigest

plugins {
    id("com.android.library")
    id("org.jetbrains.kotlin.android")
}

// Managed by scripts/update-manifest (do not rename this map or its entries).
val libmpvAndroidAssets: Map<String, Pair<String, String>> = mapOf(
    "arm64-v8a" to (
        "https://github.com/arixbit/mygo-player/releases/download/native-mpv/libmpv-android-arm64-514bf4b1d1d0.so" to
            "514bf4b1d1d03569f4bfaf2511028cf6f60c8b1ac558c6055f34bd9d7aa466ee"
        ),
    "x86_64" to (
        "https://github.com/arixbit/mygo-player/releases/download/native-mpv/libmpv-android-amd64-36e990ff6d98.so" to
            "36e990ff6d9815a3bbf23c9afacacc6bec0fbcaaea5a569cdf76cf7659fca390"
        ),
)

val generatedJniLibsDir = layout.buildDirectory.dir("generated/libmpvJniLibs")

fun sha256Hex(file: File): String {
    val digest = MessageDigest.getInstance("SHA-256")
    file.inputStream().use { input ->
        val buf = ByteArray(64 * 1024)
        while (true) {
            val n = input.read(buf)
            if (n <= 0) break
            digest.update(buf, 0, n)
        }
    }
    return digest.digest().joinToString("") { "%02x".format(it) }
}

val prepareLibmpvJniLibs = tasks.register("prepareLibmpvJniLibs") {
    val outRoot = generatedJniLibsDir.get().asFile
    outputs.dir(outRoot)

    val requestedAbis = (project.findProperty("mygoAbis") as? String)
        ?.split(",")
        ?.map { it.trim() }
        ?.filter { it.isNotEmpty() }
        ?.ifEmpty { null }
        ?: listOf("arm64-v8a")
    val localOverrideDir = System.getenv("MYGO_NATIVE_MPV_ANDROID_DIR")?.trim().orEmpty()

    inputs.property("abis", requestedAbis)
    inputs.property("localOverrideDir", localOverrideDir)
    if (localOverrideDir.isEmpty()) {
        inputs.property("assets", requestedAbis.map { libmpvAndroidAssets[it].toString() })
    } else {
        inputs.files(requestedAbis.map { File(File(localOverrideDir, it), "libmpv.so") })
    }

    doLast {
        for (abi in requestedAbis) {
            val dstDir = File(outRoot, abi)
            dstDir.mkdirs()
            val dst = File(dstDir, "libmpv.so")

            if (localOverrideDir.isNotEmpty()) {
                val localFile = File(File(localOverrideDir, abi), "libmpv.so")
                if (!localFile.isFile) {
                    throw GradleException(
                        "mobilempv: MYGO_NATIVE_MPV_ANDROID_DIR is set but missing ${localFile.absolutePath}"
                    )
                }
                localFile.copyTo(dst, overwrite = true)
                continue
            }

            val asset = libmpvAndroidAssets[abi]
                ?: throw GradleException(
                    "mobilempv: unsupported Android ABI '$abi' (supported: ${libmpvAndroidAssets.keys.joinToString(", ")}; " +
                        "or set MYGO_NATIVE_MPV_ANDROID_DIR)"
                )
            val (url, expectedSha) = asset
            if (expectedSha.all { it == '0' }) {
                throw GradleException(
                    "mobilempv: prebuilt Android libmpv.so for '$abi' is not published yet; " +
                        "run scripts/build-libmpv-android.sh and set MYGO_NATIVE_MPV_ANDROID_DIR, or publish via CI"
                )
            }

            val cacheDir = File(File(System.getProperty("user.home"), ".cache/mygo/natives"), expectedSha)
            cacheDir.mkdirs()
            val cached = File(cacheDir, "libmpv.so")
            if (!cached.isFile || sha256Hex(cached) != expectedSha) {
                val tmp = File.createTempFile("libmpv-", ".so", cacheDir)
                try {
                    URI(url).toURL().openStream().use { input ->
                        tmp.outputStream().use { output -> input.copyTo(output) }
                    }
                    val actualSha = sha256Hex(tmp)
                    if (actualSha != expectedSha) {
                        throw GradleException(
                            "mobilempv: SHA-256 mismatch for $url (expected $expectedSha, got $actualSha)"
                        )
                    }
                    Files.move(tmp.toPath(), cached.toPath(), StandardCopyOption.REPLACE_EXISTING)
                } finally {
                    tmp.delete()
                }
            }
            cached.copyTo(dst, overwrite = true)
        }
        outRoot.listFiles()?.filter { it.name !in requestedAbis }?.forEach {
            if (!it.deleteRecursively()) throw GradleException("mobilempv: cannot remove stale JNI output $it")
        }
    }
}

android {
    namespace = "com.github.arixbit.mygo_player.internal.mobilempv"

    sourceSets {
        getByName("main") {
            jniLibs.srcDir(generatedJniLibsDir)
        }
    }

    externalNativeBuild {
        cmake {
            path = file("src/main/c/CMakeLists.txt")
        }
    }
}

tasks.matching { it.name == "preBuild" }.configureEach {
    dependsOn(prepareLibmpvJniLibs)
}

dependencies {
}
