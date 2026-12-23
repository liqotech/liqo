// Copyright 2019-2026 The Liqo Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package portforwarder

import (
	"io"
	"net"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
)

func TestPortForwarder(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "PortForwarder Suite")
}

// fakeDialer establishes a SPDY connection over the given network connection, and signals when the latter is closed.
type fakeDialer struct {
	net.Conn
	closed chan struct{}
}

func (d *fakeDialer) Dial(...string) (httpstream.Connection, string, error) {
	conn, err := spdy.NewClientConnection(d)
	return conn, PortForwardProtocolV1Name, err
}

func (d *fakeDialer) Close() error {
	close(d.closed)
	return d.Conn.Close()
}

var _ = Describe("PortForwarder", func() {
	var (
		client, server          net.Conn
		dataStream, errorStream httpstream.Stream
		dialer                  *fakeDialer
		stop                    chan struct{}
		result                  chan error
	)

	BeforeEach(func() {
		var local, input net.Conn
		local, server = net.Pipe()
		client, input = net.Pipe()
		DeferCleanup(server.Close)
		DeferCleanup(client.Close)

		streams := make(chan httpstream.Stream, 2)
		_, err := spdy.NewServerConnection(server, func(stream httpstream.Stream, _ <-chan struct{}) error {
			streams <- stream
			return nil
		})
		Expect(err).ToNot(HaveOccurred())

		dialer, result = &fakeDialer{Conn: local, closed: make(chan struct{})}, make(chan error, 1)
		stop = make(chan struct{})
		forwarder, err := New(dialer, []string{"80"}, stop, nil, nil, nil, input)
		Expect(err).ToNot(HaveOccurred())
		go func() { result <- forwarder.ForwardPorts() }()

		Eventually(streams).Should(Receive(&errorStream))
		Eventually(streams).Should(Receive(&dataStream))
	})

	DescribeTable("should return and close the remote connection", func(terminate func(), expected OmegaMatcher) {
		terminate()
		Eventually(result).Should(Receive(expected))
		Eventually(dialer.closed).Should(BeClosed())
	},
		Entry("when the forwarded connection terminates", func() {
			_, _ = dataStream.Write([]byte("hello"))
			_, _ = errorStream.Close(), dataStream.Close()
			received := make([]byte, 5)
			Expect(io.ReadFull(client, received)).To(Equal(5))
			Expect(string(received)).To(Equal("hello"))
		}, BeNil()),
		Entry("when the remote side reports an error", func() {
			_, _ = errorStream.Write([]byte("connection refused"))
			_, _ = errorStream.Close(), dataStream.Close()
		}, MatchError(ContainSubstring("connection refused"))),
		Entry("when the client leaves while the remote side is still sending data", func() {
			_ = client.Close()
			_, _ = dataStream.Write([]byte("hello"))
		}, BeNil()),
		Entry("when the remote connection is lost", func() { _ = server.Close() }, MatchError(ErrLostConnectionToPod)),
		Entry("when stopped during a transfer", func() { close(stop) }, BeNil()),
	)
})
