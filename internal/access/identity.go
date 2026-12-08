package access

// Identity is sealed: an actor has exactly one authentication origin.
type Identity interface{ identity() }
type SessionIdentity struct{ Hash string }
type KeyIdentity struct{ Hash, Purpose string }
type PluginIdentity struct{ Origin Identity }

type ScheduleIdentity struct {
	Configuration, Approval, Action string
	Version                         int64
}

func (PluginIdentity) identity() {}

func (SessionIdentity) identity()  {}
func (KeyIdentity) identity()      {}
func (ScheduleIdentity) identity() {}

func (a Actor) origin() Identity {
	if plugin, ok := a.Identity.(PluginIdentity); ok {
		return plugin.Origin
	}
	return a.Identity
}

func (a Actor) ForPlugin() Actor {
	if _, ok := a.Identity.(PluginIdentity); ok {
		return a
	}
	a.Identity = PluginIdentity{Origin: a.Identity}
	return a
}

func (a Actor) PluginCaller() (Actor, bool) {
	plugin, ok := a.Identity.(PluginIdentity)
	if ok {
		a.Identity = plugin.Origin
	}
	return a, ok
}

func (a Actor) SessionHash() string        { value, _ := a.origin().(SessionIdentity); return value.Hash }
func (a Actor) APIKeyHash() string         { value, _ := a.origin().(KeyIdentity); return value.Hash }
func (a Actor) APIKeyPurpose() string      { value, _ := a.origin().(KeyIdentity); return value.Purpose }
func (a Actor) Schedule() ScheduleIdentity { value, _ := a.origin().(ScheduleIdentity); return value }
