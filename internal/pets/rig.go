package pets

func between(value *float64, min, max float64) bool {
	return value != nil && *value >= min && *value <= max
}

type point struct {
	X *float64 `json:"x"`
	Y *float64 `json:"y"`
}

func (p point) valid() bool { return between(p.X, 0, 256) && between(p.Y, 0, 256) }

type bounds struct {
	Left   *float64 `json:"left"`
	Top    *float64 `json:"top"`
	Right  *float64 `json:"right"`
	Bottom *float64 `json:"bottom"`
}

type rigLayout struct {
	Head          bounds   `json:"head"`
	IdleNeck      point    `json:"idleNeck"`
	IdleFloor     *float64 `json:"idleFloor"`
	WalkFloor     *float64 `json:"walkFloor"`
	WalkNecks     []point  `json:"walkNecks"`
	WalkFullFrame bool     `json:"walkFullFrame,omitempty"`
}

func (l rigLayout) valid() bool {
	h := l.Head
	if !between(h.Left, 0, 256) || !between(h.Top, 0, 256) || !between(h.Right, 0, 256) || !between(h.Bottom, 0, 256) ||
		*h.Left >= *h.Right || *h.Top >= *h.Bottom || !l.IdleNeck.valid() ||
		!between(l.IdleFloor, 0, 256) || *l.IdleFloor <= *l.IdleNeck.Y || !between(l.WalkFloor, 0, 256) || len(l.WalkNecks) != 12 {
		return false
	}
	for _, neck := range l.WalkNecks {
		if !neck.valid() || *neck.Y >= *l.WalkFloor {
			return false
		}
	}
	return true
}

type eye struct {
	point
	RX    *float64 `json:"rx"`
	RY    *float64 `json:"ry"`
	Angle *float64 `json:"angle"`
}

type face struct {
	Neck  point         `json:"neck"`
	Eyes  *[]eye        `json:"eyes,omitempty"`
	Tones *[][]*float64 `json:"tones,omitempty"`
}

func (f face) valid() bool {
	if !f.Neck.valid() {
		return false
	}
	if f.Eyes != nil {
		if len(*f.Eyes) < 1 || len(*f.Eyes) > 2 {
			return false
		}
		for _, eye := range *f.Eyes {
			if !eye.point.valid() || !between(eye.RX, 0, 64) || *eye.RX == 0 ||
				!between(eye.RY, 0, 64) || *eye.RY == 0 || !between(eye.Angle, -180, 180) {
				return false
			}
		}
	}
	if f.Tones == nil {
		return true
	}
	if len(*f.Tones) > 2 {
		return false
	}
	for _, tone := range *f.Tones {
		if len(tone) != 3 {
			return false
		}
		for _, channel := range tone {
			if !between(channel, -255, 255) {
				return false
			}
		}
	}
	return true
}

type rigFaces struct {
	Idle    *face `json:"idle"`
	Waiting *face `json:"waiting,omitempty"`
	Running *face `json:"running,omitempty"`
	Review  *face `json:"review,omitempty"`
	Failed  *face `json:"failed,omitempty"`
	Waving  *face `json:"waving,omitempty"`
	Jumping *face `json:"jumping,omitempty"`
	Sit     *face `json:"sit,omitempty"`
	Nap     *face `json:"nap,omitempty"`
	Hang    *face `json:"hang,omitempty"`
	Peek    *face `json:"peek,omitempty"`
	Sprint  *face `json:"sprint,omitempty"`
}

type rigEyes struct {
	Model   string `json:"model"`
	White   string `json:"white"`
	Ink     string `json:"ink"`
	Texture struct {
		point
		Column *int `json:"column"`
	} `json:"texture"`
}

type typingArm struct {
	Pivot point    `json:"pivot"`
	Clip  string   `json:"clip"`
	Lift  *float64 `json:"lift"`
}

func (a typingArm) valid() bool {
	return a.Pivot.valid() && between(a.Lift, 1, 20) && len(a.Clip) <= 4096 && clipPattern.MatchString(a.Clip)
}

type typingRig struct {
	OffsetY *float64  `json:"offsetY"`
	Scale   *float64  `json:"scale,omitempty"`
	CycleMS int       `json:"cycleMs"`
	Near    typingArm `json:"near"`
	Far     typingArm `json:"far"`
}

func (t typingRig) valid() bool {
	return between(t.OffsetY, -64, 64) && (t.Scale == nil || between(t.Scale, 0.5, 2)) &&
		t.CycleMS >= 600 && t.CycleMS <= 6000 && t.Near.valid() && t.Far.valid()
}

type rig struct {
	Layout  rigLayout  `json:"layout"`
	Faces   rigFaces   `json:"faces"`
	Eyes    rigEyes    `json:"eyes"`
	ArmEdge *float64   `json:"armEdge"`
	Typing  *typingRig `json:"typing,omitempty"`
}

func (r rig) valid() bool {
	eyes, faces := r.Eyes, r.Faces
	if !r.Layout.valid() || !between(r.ArmEdge, 0, 100) || faces.Idle == nil ||
		(eyes.Model != "textured" && eyes.Model != "stitched" && eyes.Model != "ink") ||
		!colorPattern.MatchString(eyes.White) || !colorPattern.MatchString(eyes.Ink) ||
		!eyes.Texture.point.valid() || eyes.Texture.Column == nil || *eyes.Texture.Column < 0 || *eyes.Texture.Column > 2 {
		return false
	}
	for _, f := range []*face{faces.Idle, faces.Waiting, faces.Running, faces.Review, faces.Failed, faces.Waving,
		faces.Jumping, faces.Sit, faces.Nap, faces.Hang, faces.Peek, faces.Sprint} {
		if f != nil && !f.valid() {
			return false
		}
	}
	return r.Typing == nil || r.Typing.valid()
}
