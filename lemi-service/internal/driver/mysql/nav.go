package mysql

import (
	"context"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// Navigate 实现 driver.Navigator：用通用的关系库适配器生成对象树；连接设置了默认库时只显示这个库（与网页版旧对象树一致）。
func (c *Conn) Navigate(ctx context.Context, req driver.NavRequest) (*driver.NavResult, error) {
	return driver.NavigateSQL(ctx, c, (&Driver{}).Info(), req, driver.SQLNavOptions{OnlyDatabase: c.cfg.Str("database")})
}

var _ driver.Navigator = (*Conn)(nil)
