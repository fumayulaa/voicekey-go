package com.brycewg.asrkb.aidl

import android.os.Parcel
import android.os.Parcelable

data class SpeechConfig(
    val vendorId: String? = null,
    val streamingPreferred: Boolean = true,
    val punctuationEnabled: Boolean? = null,
    val autoStopOnSilence: Boolean? = null,
    val sessionTag: String? = null
) : Parcelable {
    override fun writeToParcel(dest: Parcel, flags: Int) {
        dest.writeString(vendorId)
        dest.writeInt(if (streamingPreferred) 1 else 0)
        writeNullableBoolean(dest, punctuationEnabled)
        writeNullableBoolean(dest, autoStopOnSilence)
        dest.writeString(sessionTag)
    }

    override fun describeContents(): Int = 0

    companion object CREATOR : Parcelable.Creator<SpeechConfig> {
        override fun createFromParcel(p: Parcel): SpeechConfig = SpeechConfig(
            vendorId = p.readString(),
            streamingPreferred = p.readInt() != 0,
            punctuationEnabled = readNullableBoolean(p),
            autoStopOnSilence = readNullableBoolean(p),
            sessionTag = p.readString()
        )

        override fun newArray(size: Int): Array<SpeechConfig?> = arrayOfNulls(size)

        private fun writeNullableBoolean(dest: Parcel, v: Boolean?) {
            dest.writeInt(when (v) { null -> -1; true -> 1; false -> 0 })
        }

        private fun readNullableBoolean(p: Parcel): Boolean? = when (p.readInt()) {
            -1 -> null
            0 -> false
            else -> true
        }
    }
}
