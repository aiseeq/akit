package edit

import "strings"

// splices — места замен одной правки в файле: смещения вставленного в тексте до правки, по возрастанию.
type splices struct {
	at             []int
	oldLen, newLen int
}

// forward переводит смещения текста до правки в смещения после неё; offs идут по возрастанию и меняются на месте.
// Место внутри заменённого куска — начало вставки.
func (s splices) forward(offs []int) {
	i := 0
	for k, off := range offs {
		for i < len(s.at) && s.at[i] < off && s.at[i]+s.oldLen <= off { // своё начало на месте и при пустом старом тексте
			i++
		}
		if i < len(s.at) && s.at[i] < off {
			off = s.at[i]
		}
		offs[k] = off + i*(s.newLen-s.oldLen)
	}
}

// back — обратный перевод: место внутри вставленного — начало заменённого куска.
func (s splices) back(offs []int) {
	i, grow := 0, s.newLen-s.oldLen
	for k, off := range offs {
		for i < len(s.at) && s.at[i]+i*grow+s.newLen <= off {
			i++
		}
		if i < len(s.at) && s.at[i]+i*grow <= off {
			offs[k] = s.at[i]
			continue
		}
		offs[k] = off - i*grow
	}
}

// number ставит местам номера строк текста, который остался на диске: у сошедшегося плана — итогового, у отказа —
// прежнего. Промежуточный текст, где правка нашла место, никто не увидит.
func (p *Plan) number() {
	ok := p.OK()
	for i := range p.Results {
		r := &p.Results[i]
		for _, hits := range [][]Hit{r.Hits, r.Hints, r.escaped.hits} {
			for k := range hits {
				h := &hits[k]
				f := p.files[h.File]
				if ok {
					h.Lines = f.finalLines(h.offs, h.step)
				} else {
					h.Lines = f.diskLines(h.offs, h.step)
				}
			}
		}
	}
}

// finalLines — номера строк итогового текста для мест текста, каким он был после step первых правок файла.
func (f *file) finalLines(offs []int, step int) []int {
	for _, s := range f.steps[step:] {
		s.forward(offs)
	}
	return lineNumbers(f.cur, offs)
}

// diskLines — то же для текста на диске.
func (f *file) diskLines(offs []int, step int) []int {
	for i := step - 1; i >= 0; i-- {
		f.steps[i].back(offs)
	}
	return lineNumbers(f.orig, offs)
}

// lineNumbers — номера строк со смещениями offs, идущими по возрастанию.
func lineNumbers(s string, offs []int) []int {
	lines := make([]int, len(offs))
	line, at := 1, 0
	for i, off := range offs {
		line += strings.Count(s[at:off], "\n")
		at = off
		lines[i] = line
	}
	return lines
}

// lineStarts — смещения начал строк с номерами lines, идущими по возрастанию.
func lineStarts(s string, lines []int) []int {
	offs := make([]int, len(lines))
	line, at := 1, 0
	for i, want := range lines {
		for ; line < want; line++ {
			at += strings.IndexByte(s[at:], '\n') + 1
		}
		offs[i] = at
	}
	return offs
}
