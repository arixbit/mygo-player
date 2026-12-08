package com.github.arixbit.mygo_player.internal.mobilempv

import android.content.Context
import android.graphics.SurfaceTexture
import android.view.TextureView
import dev.mygo.Native
import dev.mygo.NativeCloser
import java.io.File

internal object MpvBridge {
    @Volatile
    private var loaded = false

    fun ensureLoaded() {
        if (loaded) return
        synchronized(this) {
            if (loaded) return
            System.loadLibrary("mpv_bridge")
            loaded = true
        }
    }

    @JvmStatic
    external fun nativeNewSurfaceGlobalRef(surface: android.view.Surface): Long

    @JvmStatic
    external fun nativeDeleteSurfaceGlobalRef(ref: Long)
}

fun makeRuntime(): Runtime = AndroidRuntime()

private class AndroidRuntime : Runtime {
    override fun prepare(): String {
        MpvBridge.ensureLoaded()
        // Preload libmpv.so via the Android classloader namespace so subsequent
        // dlopen("libmpv.so") from Go resolves immediately without path issues.
        System.loadLibrary("mpv")
        val libDir = Native.context.applicationInfo.nativeLibraryDir
        if (!libDir.isNullOrEmpty()) {
            val path = File(libDir, "libmpv.so")
            if (path.isFile) {
                return path.absolutePath
            }
        }
        return "libmpv.so"
    }
}

fun makeSurface(): Surface {
    MpvBridge.ensureLoaded()
    return AndroidSurface(Native.activity ?: Native.context)
}

private class AndroidSurface(context: Context) : TextureView(context), TextureView.SurfaceTextureListener, Surface {
    private var activeSurface: android.view.Surface? = null
    private var surfaceRef: Long = 0L
    private var surfaceWidth: Int = 0
    private var surfaceHeight: Int = 0
    private var callbacks: SurfaceCallbacks? = null

    init {
        // Video frames are opaque; skipping alpha blending avoids an extra GPU
        // composition pass in SurfaceFlinger / HWUI.
        isOpaque = true
        surfaceTextureListener = this
    }

    override fun attach(cb: SurfaceCallbacks): AutoCloseable {
        callbacks = cb
        if (surfaceRef != 0L) {
            cb.onAvailable(surfaceRef, surfaceWidth.toLong(), surfaceHeight.toLong())
        }
        return NativeCloser {
            if (callbacks === cb) {
                callbacks = null
            }
        }
    }

    override fun onSurfaceTextureAvailable(st: SurfaceTexture, width: Int, height: Int) {
        releaseSurface()
        val s = android.view.Surface(st)
        val ref = MpvBridge.nativeNewSurfaceGlobalRef(s)
        if (ref == 0L) {
            s.release()
            return
        }
        activeSurface = s
        surfaceRef = ref
        surfaceWidth = width
        surfaceHeight = height
        callbacks?.onAvailable(ref, width.toLong(), height.toLong())
    }

    override fun onSurfaceTextureSizeChanged(st: SurfaceTexture, width: Int, height: Int) {
        surfaceWidth = width
        surfaceHeight = height
        callbacks?.onSizeChanged(width.toLong(), height.toLong())
    }

    override fun onSurfaceTextureDestroyed(st: SurfaceTexture): Boolean {
        // Synchronously notify Go first so libmpv detaches vo=gpu / wid=0
        // before we delete the JNI global reference and release the Surface.
        callbacks?.onDestroyed()
        releaseSurface()
        return true
    }

    override fun onSurfaceTextureUpdated(st: SurfaceTexture) {
        // Frames are presented directly by libmpv's EGL/OpenGL ES swap chain.
    }

    override fun close() {
        callbacks = null
        releaseSurface()
    }

    private fun releaseSurface() {
        val ref = surfaceRef
        val s = activeSurface
        surfaceRef = 0L
        activeSurface = null
        surfaceWidth = 0
        surfaceHeight = 0
        if (ref != 0L) {
            MpvBridge.nativeDeleteSurfaceGlobalRef(ref)
        }
        s?.release()
    }
}
