package queue

// Config 指定生产者和消费者使用的 Redis 实例和逻辑数据库。
type Config struct {
	Addr     string
	Password string
	DB       int
}
