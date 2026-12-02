package sqlite

import (
	"context"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// Navigate 实现 driver.Navigator：只有 main 一个库，用通用的关系库适配器生成对象树。
func (c *Conn) Navigate(ctx context.Context, req driver.NavRequest) (*driver.NavResult, error) {
	return driver.NavigateSQL(ctx, c, (&Driver{}).Info(), req, driver.SQLNavOptions{})
}

var _ driver.Navigator = (*Conn)(nil)
