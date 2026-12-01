package core

import "helico/internal/agents/accounts"

func (s *Server) accountHomes() accounts.Homes {
	return accounts.Homes{UserHome: s.home, DataHome: s.dataHome}
}
