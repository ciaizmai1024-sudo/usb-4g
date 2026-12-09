package sms

// InformationElement is one UDH information element (IEI plus opaque bytes).
type InformationElement struct {
	Identifier byte
	Data       []byte
}

// Concatenation describes an 8-bit or 16-bit reference concatenation IE.
type Concatenation struct {
	Reference     uint16
	Total         uint16
	Sequence      uint16
	WideReference bool
}

// ParseUDH parses an octet-oriented TP-UD beginning with UDHL. On malformed or
// absent headers it returns the original data and valid=false, allowing callers
// to preserve ordinary message bytes exactly as the Python parser does.
func ParseUDH(data []byte) (elements []InformationElement, remainder []byte, valid bool) {
	if len(data) == 0 {
		return []InformationElement{}, data, false
	}
	udhLength := int(data[0])
	if udhLength == 0 || udhLength+1 > len(data) {
		return []InformationElement{}, data, false
	}
	info := data[1 : 1+udhLength]
	elements = make([]InformationElement, 0, 2)
	for offset := 0; offset < len(info); {
		if offset+2 > len(info) {
			return []InformationElement{}, data, false
		}
		length := int(info[offset+1])
		end := offset + 2 + length
		if end > len(info) {
			return []InformationElement{}, data, false
		}
		elements = append(elements, InformationElement{Identifier: info[offset], Data: append([]byte(nil), info[offset+2:end]...)})
		offset = end
	}
	if len(elements) == 0 {
		return []InformationElement{}, data, false
	}
	return elements, data[1+udhLength:], true
}

// FindConcatenation returns the first supported concatenation IE. Unsupported
// IEIs and malformed lengths are ignored rather than interpreted as metadata.
func FindConcatenation(elements []InformationElement) (Concatenation, bool) {
	for _, element := range elements {
		switch {
		case element.Identifier == 0x00 && len(element.Data) == 3:
			return Concatenation{Reference: uint16(element.Data[0]), Total: uint16(element.Data[1]), Sequence: uint16(element.Data[2])}, true
		case element.Identifier == 0x08 && len(element.Data) == 4:
			return Concatenation{Reference: uint16(element.Data[0])<<8 | uint16(element.Data[1]), Total: uint16(element.Data[2]), Sequence: uint16(element.Data[3]), WideReference: true}, true
		case (element.Identifier == 0x22 || element.Identifier == 0x24) && len(element.Data) >= 5:
			sequence := uint16(element.Data[4])
			if len(element.Data) >= 6 {
				sequence = uint16(element.Data[4])<<8 | uint16(element.Data[5])
			}
			return Concatenation{Reference: uint16(element.Data[0])<<8 | uint16(element.Data[1]),
				Total: uint16(element.Data[2])<<8 | uint16(element.Data[3]), Sequence: sequence, WideReference: true}, true
		}
	}
	return Concatenation{}, false
}
