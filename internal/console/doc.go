// Package console drives and reads a virtual machine's text console without
// knowing how it is reached.
//
// It provides four transport-agnostic pieces:
//
//   - A US-layout key map that turns key specifications ("ctrl-alt-delete",
//     "f2", "shift-tab") and literal text into QEMU qcode chords.
//   - A QMP client that speaks the QEMU Machine Protocol over any
//     io.ReadWriteCloser, such as a unix socket or a subprocess's stdio.
//   - A Linux /dev/vcsa parser that decodes a screen snapshot into text.
//   - A binary PPM (P6) decoder for QMP screendump output, with a PNG helper.
//
// The package performs no dialing, privilege escalation or file access; the
// caller supplies connections and byte streams.
package console
