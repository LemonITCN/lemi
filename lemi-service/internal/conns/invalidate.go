package conns

// Invalidate 同步关闭连接的全部连接池与控制台会话（备份还原替换了 SQLite 文件后，旧句柄不能再用）。
func (s *Service) Invalidate(id string) {
	s.sessions.closeConn(id)
	for _, e := range s.takePools(id) {
		closeEntry(e)
	}
}
