package com.github.arixbit.mygo_player.internal.mobilempv

import android.content.Context
import android.view.SurfaceHolder
import android.view.SurfaceView
import android.view.ViewGroup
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

/**
 * Hardware-composited SurfaceView video surface embedded underneath MyGo's
 * translucent on-top UI SurfaceView. Using SurfaceView instead of TextureView
 * lets libmpv present directly to SurfaceFlinger / HWC without per-frame HWUI
 * GPU copies or UI-thread invalidations, cutting steady-state CPU/GPU overhead
 * on 60fps zero-copy MediaCodec playback.
 */
private class AndroidSurface(context: Context) : SurfaceView(context), SurfaceHolder.Callback, Surface {
    private var surfaceRef: Long = 0L
    private var surfaceWidth: Int = 0
    private var surfaceHeight: Int = 0
    private var callbacks: SurfaceCallbacks? = null
    private var lastLPWidth = Int.MIN_VALUE
    private var lastLPHeight = Int.MIN_VALUE
    private var lastLPLeft = Int.MIN_VALUE
    private var lastLPTop = Int.MIN_VALUE

    init {
        holder.addCallback(this)
    }

    override fun setLayoutParams(params: ViewGroup.LayoutParams?) {
        val mlp = params as? ViewGroup.MarginLayoutParams
        val w = params?.width ?: Int.MIN_VALUE
        val h = params?.height ?: Int.MIN_VALUE
        val l = mlp?.leftMargin ?: 0
        val t = mlp?.topMargin ?: 0
        if (params === layoutParams && w == lastLPWidth && h == lastLPHeight && l == lastLPLeft && t == lastLPTop) {
            return
        }
        lastLPWidth = w
        lastLPHeight = h
        lastLPLeft = l
        lastLPTop = t
        super.setLayoutParams(params)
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

    override fun surfaceCreated(holder: SurfaceHolder) {
        releaseSurfaceRef()
        val s = holder.surface ?: return
        val ref = MpvBridge.nativeNewSurfaceGlobalRef(s)
        if (ref == 0L) {
            return
        }
        val frame = holder.surfaceFrame
        surfaceRef = ref
        surfaceWidth = frame.width()
        surfaceHeight = frame.height()
        callbacks?.onAvailable(ref, surfaceWidth.toLong(), surfaceHeight.toLong())
    }

    override fun surfaceChanged(holder: SurfaceHolder, format: Int, width: Int, height: Int) {
        surfaceWidth = width
        surfaceHeight = height
        if (surfaceRef == 0L) {
            val s = holder.surface ?: return
            val ref = MpvBridge.nativeNewSurfaceGlobalRef(s)
            if (ref == 0L) return
            surfaceRef = ref
            callbacks?.onAvailable(ref, width.toLong(), height.toLong())
            return
        }
        callbacks?.onSizeChanged(width.toLong(), height.toLong())
    }

    override fun surfaceDestroyed(holder: SurfaceHolder) {
        // Synchronously notify Go first so libmpv detaches vo=gpu / wid=0
        // before Android invalidates the Surface and we delete the JNI ref.
        callbacks?.onDestroyed()
        releaseSurfaceRef()
    }

    override fun close() {
        callbacks = null
        holder.removeCallback(this)
        releaseSurfaceRef()
    }

    private fun releaseSurfaceRef() {
        val ref = surfaceRef
        surfaceRef = 0L
        surfaceWidth = 0
        surfaceHeight = 0
        if (ref != 0L) {
            MpvBridge.nativeDeleteSurfaceGlobalRef(ref)
        }
    }
}
