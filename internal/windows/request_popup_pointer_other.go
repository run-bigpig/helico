//go:build !darwin

package windows

type popupPointerTracker struct{}

func (*RequestPopup) trackPointer() {}
func (*RequestPopup) stopPointer()  {}
